use std::{collections::HashMap, sync::Arc};

use arc_swap::ArcSwap;
use chrono::{DateTime, Utc};
use secrecy::{ExposeSecret, SecretString};
use uuid::Uuid;

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum HostOauthCredentialStatus {
    Active,
    Draining,
    Unavailable,
    Disabled,
}

impl HostOauthCredentialStatus {
    pub(crate) fn parse(value: &str) -> Option<Self> {
        match value {
            "active" => Some(Self::Active),
            "draining" => Some(Self::Draining),
            "unavailable" => Some(Self::Unavailable),
            "disabled" => Some(Self::Disabled),
            _ => None,
        }
    }
}

pub struct HostOauthCredential<T = ()> {
    credential_id: Uuid,
    access_token: SecretString,
    access_token_expires_at: Option<DateTime<Utc>>,
    refresh_generation: i64,
    status: HostOauthCredentialStatus,
    context: T,
}

impl<T> std::fmt::Debug for HostOauthCredential<T> {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter
            .debug_struct("HostOauthCredential")
            .field("credential_id", &self.credential_id)
            .field("access_token", &"REDACTED")
            .field("access_token_expires_at", &self.access_token_expires_at)
            .field("refresh_generation", &self.refresh_generation)
            .field("status", &self.status)
            .finish()
    }
}

impl<T> HostOauthCredential<T> {
    #[must_use]
    pub fn new(
        credential_id: Uuid,
        access_token: String,
        access_token_expires_at: Option<DateTime<Utc>>,
        refresh_generation: i64,
        status: HostOauthCredentialStatus,
        context: T,
    ) -> Self {
        Self {
            credential_id,
            access_token: SecretString::from(access_token),
            access_token_expires_at,
            refresh_generation,
            status,
            context,
        }
    }

    #[must_use]
    pub fn credential_id(&self) -> Uuid {
        self.credential_id
    }

    #[must_use]
    pub const fn context(&self) -> &T {
        &self.context
    }

    #[must_use]
    pub fn access_token(&self) -> &str {
        self.access_token.expose_secret()
    }

    #[must_use]
    pub const fn refresh_generation(&self) -> i64 {
        self.refresh_generation
    }

    #[must_use]
    pub fn access_token_expired(&self) -> bool {
        self.access_token_expires_at
            .is_some_and(|expires_at| expires_at <= Utc::now())
    }
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum HostOauthCredentialUnavailable {
    Missing,
    Draining,
    Unavailable,
    Disabled,
    Expired,
}

type CredentialSnapshot<T> = HashMap<Uuid, Arc<HostOauthCredential<T>>>;

pub struct HostOauthCredentialRuntime<T = ()> {
    snapshot: Arc<ArcSwap<CredentialSnapshot<T>>>,
}

impl<T> Clone for HostOauthCredentialRuntime<T> {
    fn clone(&self) -> Self {
        Self {
            snapshot: Arc::clone(&self.snapshot),
        }
    }
}

impl<T> Default for HostOauthCredentialRuntime<T> {
    fn default() -> Self {
        Self {
            snapshot: Arc::new(ArcSwap::from_pointee(HashMap::new())),
        }
    }
}

impl<T> HostOauthCredentialRuntime<T> {
    pub fn replace(&self, records: impl IntoIterator<Item = HostOauthCredential<T>>) {
        let credentials = records
            .into_iter()
            .map(|record| (record.credential_id, Arc::new(record)))
            .collect();
        self.snapshot.store(Arc::new(credentials));
    }

    pub(super) fn generation(&self, id: Uuid) -> Option<i64> {
        self.snapshot
            .load()
            .get(&id)
            .map(|lease| lease.refresh_generation)
    }

    pub fn credential(
        &self,
        credential_id: Uuid,
        affinity_cache_hit: bool,
    ) -> Result<Arc<HostOauthCredential<T>>, HostOauthCredentialUnavailable> {
        let snapshot = self.snapshot.load();
        let credential = snapshot
            .get(&credential_id)
            .cloned()
            .ok_or(HostOauthCredentialUnavailable::Missing)?;
        match credential.status {
            HostOauthCredentialStatus::Disabled => Err(HostOauthCredentialUnavailable::Disabled),
            HostOauthCredentialStatus::Unavailable => {
                Err(HostOauthCredentialUnavailable::Unavailable)
            }
            HostOauthCredentialStatus::Draining if !affinity_cache_hit => {
                Err(HostOauthCredentialUnavailable::Draining)
            }
            HostOauthCredentialStatus::Active | HostOauthCredentialStatus::Draining => {
                if credential.access_token_expired() {
                    Err(HostOauthCredentialUnavailable::Expired)
                } else {
                    Ok(credential)
                }
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use chrono::Duration;

    fn record(
        status: HostOauthCredentialStatus,
        expires_at: Option<DateTime<Utc>>,
    ) -> HostOauthCredential<&'static str> {
        HostOauthCredential::new(
            Uuid::from_u128(1),
            "access-token".into(),
            expires_at,
            7,
            status,
            "account-123",
        )
    }

    #[test]
    fn draining_credentials_are_available_only_to_existing_affinity_sessions() {
        let runtime = HostOauthCredentialRuntime::default();
        runtime.replace(vec![record(
            HostOauthCredentialStatus::Draining,
            Some(Utc::now() + Duration::hours(1)),
        )]);

        assert_eq!(
            runtime.credential(Uuid::from_u128(1), false).unwrap_err(),
            HostOauthCredentialUnavailable::Draining
        );
        let credential = runtime.credential(Uuid::from_u128(1), true).unwrap();
        assert_eq!(*credential.context(), "account-123");
        assert_eq!(credential.refresh_generation(), 7);
    }

    #[test]
    fn expired_tokens_are_unavailable_even_when_the_status_is_active() {
        let runtime = HostOauthCredentialRuntime::default();
        runtime.replace(vec![record(
            HostOauthCredentialStatus::Active,
            Some(Utc::now() - Duration::seconds(1)),
        )]);

        assert_eq!(
            runtime.credential(Uuid::from_u128(1), true).unwrap_err(),
            HostOauthCredentialUnavailable::Expired
        );
    }

    #[test]
    fn explicit_credential_state_takes_precedence_over_token_expiration() {
        let runtime = HostOauthCredentialRuntime::default();
        runtime.replace(vec![record(
            HostOauthCredentialStatus::Disabled,
            Some(Utc::now() - Duration::seconds(1)),
        )]);

        assert_eq!(
            runtime.credential(Uuid::from_u128(1), true).unwrap_err(),
            HostOauthCredentialUnavailable::Disabled
        );
    }

    #[test]
    fn debug_output_redacts_access_tokens() {
        let runtime = HostOauthCredentialRuntime::default();
        runtime.replace(vec![record(HostOauthCredentialStatus::Active, None)]);
        let credential = runtime.credential(Uuid::from_u128(1), false).unwrap();
        let reused = runtime.credential(Uuid::from_u128(1), false).unwrap();
        let debug = format!("{credential:?}");

        assert!(Arc::ptr_eq(&credential, &reused));
        assert!(matches!(
            runtime.credential(Uuid::from_u128(3), false),
            Err(HostOauthCredentialUnavailable::Missing)
        ));
        assert!(debug.contains("REDACTED"));
        assert!(!debug.contains("access-token"));
    }
}
