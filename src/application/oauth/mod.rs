//! Host-managed OAuth flow, outbound protocol, and credential leasing.

pub(crate) mod protocol;
mod runtime;

use std::{
    collections::HashMap,
    sync::{Arc, Mutex},
};

use ai_gateway_connector_host::Plugin;
use base64::{Engine, engine::general_purpose::URL_SAFE_NO_PAD};
use chrono::{DateTime, Utc};
use rand::Rng;
use serde_json::Value;
use sha2::{Digest, Sha256};
use subtle::ConstantTimeEq;
use thiserror::Error;
use tokio::sync::watch;
use uuid::Uuid;

pub use protocol::{
    ExchangedTokens, HostOauthClient, HostOauthEndpoints, HostOauthRefreshPlan, RefreshedTokens,
};
pub use runtime::{
    HostOauthCredential, HostOauthCredentialRuntime, HostOauthCredentialStatus,
    HostOauthCredentialUnavailable,
};

const OAUTH_FLOW_TTL: chrono::Duration = chrono::Duration::minutes(15);

type RefreshSlots<E> = Mutex<HashMap<Uuid, RefreshSlot<E>>>;

#[derive(Clone)]
struct RefreshSlot<E> {
    generation: Option<i64>,
    result: watch::Receiver<Option<Result<(), E>>>,
}

struct RefreshReservation<'a, E> {
    slots: &'a RefreshSlots<E>,
    credential_id: Uuid,
}

impl<E> Drop for RefreshReservation<'_, E> {
    fn drop(&mut self) {
        self.slots.lock().unwrap().remove(&self.credential_id);
    }
}

pub struct StartedOauth {
    pub authorization_url: String,
    pub state_hash: [u8; 32],
    pub code_verifier: String,
    pub expires_at: DateTime<Utc>,
}

pub struct HostOauthService<T = (), E = HostOauthError> {
    credentials: HostOauthCredentialRuntime<T>,
    refresh_slots: Arc<RefreshSlots<E>>,
}

impl<T, E> Clone for HostOauthService<T, E> {
    fn clone(&self) -> Self {
        Self {
            credentials: self.credentials.clone(),
            refresh_slots: Arc::clone(&self.refresh_slots),
        }
    }
}

impl<T, E> Default for HostOauthService<T, E> {
    fn default() -> Self {
        Self {
            credentials: HostOauthCredentialRuntime::default(),
            refresh_slots: Arc::default(),
        }
    }
}

impl<T, E> HostOauthService<T, E> {
    pub fn runtime(&self) -> &HostOauthCredentialRuntime<T> {
        &self.credentials
    }

    pub fn start(
        &self,
        plugin: &Plugin,
        endpoints: &HostOauthEndpoints,
    ) -> Result<StartedOauth, HostOauthError> {
        let mut verifier_bytes = [0_u8; 64];
        let mut state_bytes = [0_u8; 32];
        let mut rng = rand::rng();
        rng.fill_bytes(&mut verifier_bytes);
        rng.fill_bytes(&mut state_bytes);
        let code_verifier = URL_SAFE_NO_PAD.encode(verifier_bytes);
        let challenge = URL_SAFE_NO_PAD.encode(Sha256::digest(code_verifier.as_bytes()));
        let state = URL_SAFE_NO_PAD.encode(state_bytes);
        let authorization_url = endpoints.authorize_url(plugin, &challenge, &state)?;
        Ok(StartedOauth {
            authorization_url,
            state_hash: state_hash(plugin.generation_id(), &state),
            code_verifier,
            expires_at: Utc::now() + OAUTH_FLOW_TTL,
        })
    }

    pub fn callback_code(
        &self,
        plugin: &Plugin,
        url: &str,
        expected_state_hash: &[u8],
        expires_at: DateTime<Utc>,
    ) -> Result<String, HostOauthError> {
        if expires_at <= Utc::now() {
            return Err(HostOauthError::OauthFlowExpired);
        }
        let callback = protocol::parse_callback_url(plugin, url)?;
        if !state_matches(expected_state_hash, plugin.generation_id(), &callback.state) {
            return Err(HostOauthError::OauthStateMismatch);
        }
        Ok(callback.code)
    }

    /// Joins an in-flight refresh for the observed generation. Forced refreshes
    /// wait for the credential's active flight and then run independently.
    /// The refresh operation checks the stored generation under its write lock.
    pub async fn refresh_once(
        &self,
        credential_id: Uuid,
        observed_generation: Option<i64>,
        refresh: impl AsyncFnOnce() -> Result<(), E>,
    ) -> Result<(), E>
    where
        E: Clone,
    {
        loop {
            let flight = {
                let mut slots = self.refresh_slots.lock().unwrap();
                if let Some(slot) = slots.get(&credential_id) {
                    Err(slot.clone())
                } else {
                    if observed_generation.is_some_and(|generation| {
                        self.credentials
                            .generation(credential_id)
                            .is_some_and(|current| current > generation)
                    }) {
                        return Ok(());
                    }
                    let (result, receiver) = watch::channel(None);
                    slots.insert(
                        credential_id,
                        RefreshSlot {
                            generation: observed_generation,
                            result: receiver,
                        },
                    );
                    Ok((
                        RefreshReservation {
                            slots: &self.refresh_slots,
                            credential_id,
                        },
                        result,
                    ))
                }
            };
            match flight {
                Ok((reservation, sender)) => {
                    let result = refresh().await;
                    drop(reservation);
                    sender.send_replace(Some(result.clone()));
                    return result;
                }
                Err(mut slot) => {
                    let result = slot.result.wait_for(Option::is_some).await;
                    if observed_generation.is_some()
                        && observed_generation == slot.generation
                        && let Ok(result) = result
                    {
                        return result.as_ref().unwrap().clone();
                    }
                }
            }
        }
    }
}

fn state_hash(generation: &str, state: &str) -> [u8; 32] {
    let mut hash = Sha256::new();
    hash.update(b"ai-gateway/oauth-generation/v1\0");
    hash.update((generation.len() as u64).to_be_bytes());
    hash.update(generation.as_bytes());
    hash.update(state.as_bytes());
    hash.finalize().into()
}

fn state_matches(expected_hash: &[u8], generation: &str, state: &str) -> bool {
    let actual = state_hash(generation, state);
    expected_hash.len() == actual.len() && expected_hash.ct_eq(&actual).into()
}

#[derive(Clone, Debug, Error)]
pub enum HostOauthError {
    #[error("OAuth connector plugin is unavailable")]
    PluginUnavailable,
    #[error("invalid OAuth endpoint configuration")]
    InvalidEndpoint,
    #[error("invalid OAuth callback URL")]
    InvalidCallback,
    #[error("OAuth authorization was denied")]
    OauthDenied,
    #[error("OAuth flow expired or was already completed")]
    OauthFlowExpired,
    #[error("OAuth callback state did not match")]
    OauthStateMismatch,
    #[error("OAuth credential is invalid")]
    InvalidCredential,
    #[error("invalid OAuth token response")]
    InvalidTokenResponse,
    #[error("OAuth token endpoint returned HTTP {0}")]
    TokenEndpointStatus(u16),
    #[error(transparent)]
    RetryableRefreshRejection(Box<HostOauthError>),
    #[error("refresh token is no longer valid")]
    RefreshTokenInvalid,
    #[error("connector reported a protocol error")]
    Protocol(Value),
    #[error("OAuth upstream request timed out")]
    UpstreamTimeout,
    #[error("OAuth upstream request failed")]
    UpstreamUnavailable,
    #[error("OAuth upstream response is too large")]
    UpstreamResponseTooLarge,
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn oauth_state_comparison_accepts_only_the_original_value() {
        let hash = state_hash("artifact:1", "original");
        assert!(state_matches(&hash, "artifact:1", "original"));
        assert!(!state_matches(&hash, "artifact:1", "different"));
        assert!(!state_matches(&hash, "artifact:2", "original"));
        assert!(!state_matches(&hash, "upgraded-artifact:1", "original"));
        assert!(!state_matches(&hash[..16], "artifact:1", "original"));
    }
}
