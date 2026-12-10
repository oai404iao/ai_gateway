use std::borrow::Cow;

use crate::{
    application::oauth::{HostOauthCredential, HostOauthCredentialStatus},
    persistence::OauthCredentialRuntimeRecord,
};

pub struct CodexCredentialContext {
    pub plugin_id: Cow<'static, str>,
    pub account_id: Option<String>,
    pub is_fedramp: bool,
}

pub(super) fn compile_credential(
    record: OauthCredentialRuntimeRecord,
) -> Option<HostOauthCredential<CodexCredentialContext>> {
    Some(HostOauthCredential::new(
        record.channel_id,
        record.access_token,
        record.access_token_expires_at,
        record.refresh_generation,
        HostOauthCredentialStatus::parse(&record.runtime_status)?,
        CodexCredentialContext {
            plugin_id: if record.plugin_id == "codex" {
                Cow::Borrowed("codex")
            } else {
                Cow::Owned(record.plugin_id)
            },
            account_id: record.account_id,
            is_fedramp: record.is_fedramp,
        },
    ))
}
