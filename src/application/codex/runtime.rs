use crate::{
    application::oauth::{HostOauthCredential, HostOauthCredentialStatus},
    persistence::CodexCredentialRecord,
};

pub struct CodexCredentialContext {
    pub account_id: Option<String>,
    pub is_fedramp: bool,
}

pub(super) fn compile_credential(
    record: &CodexCredentialRecord,
) -> Option<HostOauthCredential<CodexCredentialContext>> {
    Some(HostOauthCredential::new(
        record.channel_id,
        record.access_token.clone(),
        record.access_token_expires_at,
        record.refresh_generation,
        HostOauthCredentialStatus::parse(&record.runtime_status)?,
        CodexCredentialContext {
            account_id: record.account_id.clone(),
            is_fedramp: record.is_fedramp,
        },
    ))
}
