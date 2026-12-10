use super::*;

pub(super) enum ConsoleError {
    Auth(AuthError),
    ChannelModels(ChannelModelDiscoveryError),
    Codex(CodexConnectorError),
    ControlPlane(ControlPlaneError),
    ModelSync(ModelSyncError),
    ProxyTest(ProxyTestError),
    Repository(crate::persistence::RepositoryError),
    NotFound,
    Validation,
    Forbidden,
    Internal,
}

impl From<AuthError> for ConsoleError {
    fn from(value: AuthError) -> Self {
        Self::Auth(value)
    }
}
impl From<ChannelModelDiscoveryError> for ConsoleError {
    fn from(value: ChannelModelDiscoveryError) -> Self {
        Self::ChannelModels(value)
    }
}
impl From<CodexConnectorError> for ConsoleError {
    fn from(value: CodexConnectorError) -> Self {
        Self::Codex(value)
    }
}
impl From<ControlPlaneError> for ConsoleError {
    fn from(value: ControlPlaneError) -> Self {
        Self::ControlPlane(value)
    }
}
impl From<ModelSyncError> for ConsoleError {
    fn from(value: ModelSyncError) -> Self {
        Self::ModelSync(value)
    }
}
impl From<ProxyTestError> for ConsoleError {
    fn from(value: ProxyTestError) -> Self {
        Self::ProxyTest(value)
    }
}
impl From<crate::persistence::RepositoryError> for ConsoleError {
    fn from(value: crate::persistence::RepositoryError) -> Self {
        Self::Repository(value)
    }
}

impl IntoResponse for ConsoleError {
    fn into_response(self) -> Response {
        let (status, error) = match self {
            Self::Auth(AuthError::InvalidCredentials)
            | Self::Auth(AuthError::InvalidToken)
            | Self::Auth(AuthError::InvalidInvitation) => {
                (StatusCode::UNAUTHORIZED, "unauthorized")
            }
            Self::Auth(AuthError::InvalidRegistrationCode) => (
                StatusCode::UNPROCESSABLE_ENTITY,
                "invalid_registration_code",
            ),
            Self::Auth(AuthError::RegistrationConflict) => {
                (StatusCode::CONFLICT, "registration_email_conflict")
            }
            Self::Auth(AuthError::PasswordChangeRequired) => {
                (StatusCode::FORBIDDEN, "password_change_required")
            }
            Self::Auth(AuthError::PasswordResetNotRequired) => {
                (StatusCode::CONFLICT, "password_reset_not_required")
            }
            Self::Auth(AuthError::ReauthenticationFailed) => {
                (StatusCode::FORBIDDEN, "reauthentication_failed")
            }
            Self::Auth(AuthError::NewPasswordMatchesTemporary) => (
                StatusCode::UNPROCESSABLE_ENTITY,
                "new_password_matches_temporary",
            ),
            Self::Auth(AuthError::CannotResetSelf) => (StatusCode::CONFLICT, "cannot_reset_self"),
            Self::Auth(AuthError::Forbidden) | Self::Forbidden => {
                (StatusCode::FORBIDDEN, "forbidden")
            }
            Self::Auth(AuthError::NotFound) => (StatusCode::NOT_FOUND, "not found"),
            Self::Auth(AuthError::InvalidInput) | Self::Validation => {
                (StatusCode::UNPROCESSABLE_ENTITY, "request rejected")
            }
            Self::Auth(AuthError::RateLimited) => (
                StatusCode::TOO_MANY_REQUESTS,
                "too many authentication attempts",
            ),
            Self::Auth(AuthError::Configuration) => (
                StatusCode::INTERNAL_SERVER_ERROR,
                "Console operation failed",
            ),
            Self::Auth(AuthError::Repository(error)) => {
                (repository_status(&error), repository_error_message(&error))
            }
            Self::ChannelModels(ChannelModelDiscoveryError::InvalidConfiguration) => (
                StatusCode::UNPROCESSABLE_ENTITY,
                "channel_models_invalid_configuration",
            ),
            Self::ChannelModels(ChannelModelDiscoveryError::ResponseHeaderTimeout)
            | Self::ChannelModels(ChannelModelDiscoveryError::ResponseBodyTimeout) => {
                (StatusCode::BAD_GATEWAY, "upstream_models_timeout")
            }
            Self::ChannelModels(
                ChannelModelDiscoveryError::RequestFailed
                | ChannelModelDiscoveryError::UpstreamHttpStatus(_)
                | ChannelModelDiscoveryError::ResponseBodyFailed
                | ChannelModelDiscoveryError::ResponseTooLarge
                | ChannelModelDiscoveryError::InvalidResponse,
            ) => (StatusCode::BAD_GATEWAY, "upstream_models_unavailable"),
            Self::Codex(error) => codex_error_response(&error),
            Self::ControlPlane(error) => (
                control_plane_status(&error),
                control_plane_error_message(&error),
            ),
            Self::ModelSync(ModelSyncError::InvalidSelection) => (
                StatusCode::UNPROCESSABLE_ENTITY,
                "Console operation rejected",
            ),
            Self::ModelSync(ModelSyncError::StalePreview) => {
                (StatusCode::CONFLICT, "Console operation rejected")
            }
            Self::ModelSync(ModelSyncError::Catalog(_)) => {
                (StatusCode::BAD_GATEWAY, "Console operation rejected")
            }
            Self::ModelSync(ModelSyncError::ControlPlane(error)) => (
                control_plane_status(&error),
                control_plane_error_message(&error),
            ),
            Self::ProxyTest(ProxyTestError::InvalidConfiguration) => (
                StatusCode::UNPROCESSABLE_ENTITY,
                "proxy_test_invalid_configuration",
            ),
            Self::ProxyTest(ProxyTestError::CredentialsRequired) => (
                StatusCode::UNPROCESSABLE_ENTITY,
                "proxy_test_credentials_required",
            ),
            Self::ProxyTest(ProxyTestError::NotFound) => (StatusCode::NOT_FOUND, "not found"),
            Self::ProxyTest(ProxyTestError::RateLimited) => {
                (StatusCode::TOO_MANY_REQUESTS, "proxy_test_rate_limited")
            }
            Self::ProxyTest(
                ProxyTestError::ResponseHeaderTimeout | ProxyTestError::ResponseBodyTimeout,
            ) => (StatusCode::GATEWAY_TIMEOUT, "proxy_test_timeout"),
            Self::ProxyTest(
                ProxyTestError::RequestFailed
                | ProxyTestError::ProviderUnavailable
                | ProxyTestError::ResponseBodyFailed
                | ProxyTestError::ResponseTooLarge
                | ProxyTestError::InvalidResponse,
            ) => (StatusCode::BAD_GATEWAY, "proxy_test_unavailable"),
            Self::ProxyTest(ProxyTestError::Repository(error)) => {
                (repository_status(&error), repository_error_message(&error))
            }
            Self::Repository(error) => {
                (repository_status(&error), repository_error_message(&error))
            }
            Self::NotFound => (StatusCode::NOT_FOUND, "not found"),
            Self::Internal => (
                StatusCode::INTERNAL_SERVER_ERROR,
                "Console operation failed",
            ),
        };
        (status, Json(ErrorBody::new(error))).into_response()
    }
}

pub(super) fn control_plane_status(error: &ControlPlaneError) -> StatusCode {
    match error {
        ControlPlaneError::Compile(_)
        | ControlPlaneError::Repository(crate::persistence::RepositoryError::Validation) => {
            StatusCode::UNPROCESSABLE_ENTITY
        }
        ControlPlaneError::Repository(crate::persistence::RepositoryError::NotFound) => {
            StatusCode::NOT_FOUND
        }
        ControlPlaneError::Repository(crate::persistence::RepositoryError::Conflict) => {
            StatusCode::CONFLICT
        }
        ControlPlaneError::InvalidActor => StatusCode::FORBIDDEN,
        ControlPlaneError::Repository(error) => repository_status(error),
    }
}

pub(super) fn codex_error_response(error: &CodexConnectorError) -> (StatusCode, &'static str) {
    match error {
        CodexConnectorError::ControlPlane(error) => {
            return (
                control_plane_status(error),
                control_plane_error_message(error),
            );
        }
        CodexConnectorError::Repository(error) => {
            return (repository_status(error), repository_error_message(error));
        }
        _ => {}
    }
    let status = match error {
        CodexConnectorError::ControlPlane(_) | CodexConnectorError::Repository(_) => {
            unreachable!("nested Codex errors returned above")
        }
        CodexConnectorError::CredentialNotFound | CodexConnectorError::UnknownOauthPlugin => {
            StatusCode::NOT_FOUND
        }
        CodexConnectorError::OauthFlowExpired => StatusCode::GONE,
        CodexConnectorError::UnsupportedOauthPlugin
        | CodexConnectorError::OauthStateMismatch
        | CodexConnectorError::InvalidCallback
        | CodexConnectorError::OauthDenied
        | CodexConnectorError::InvalidCredential
        | CodexConnectorError::AccountChanged
        | CodexConnectorError::InvalidJwt
        | CodexConnectorError::InvalidTokenResponse
        | CodexConnectorError::InvalidModelsResponse
        | CodexConnectorError::NoModels
        | CodexConnectorError::InvalidQuotaResponse
        | CodexConnectorError::CredentialDisabled
        | CodexConnectorError::CredentialReauthenticationRequired
        | CodexConnectorError::RefreshTokenInvalid => StatusCode::UNPROCESSABLE_ENTITY,
        CodexConnectorError::PluginUnavailable => StatusCode::SERVICE_UNAVAILABLE,
        CodexConnectorError::UpstreamTimeout => StatusCode::GATEWAY_TIMEOUT,
        CodexConnectorError::UpstreamClient(_)
        | CodexConnectorError::InvalidEndpoint
        | CodexConnectorError::InvalidProxy
        | CodexConnectorError::TokenEndpointStatus(_)
        | CodexConnectorError::CodexBackendStatus(_)
        | CodexConnectorError::UpstreamUnavailable
        | CodexConnectorError::UpstreamResponseTooLarge => StatusCode::BAD_GATEWAY,
    };
    (status, error.code())
}

pub(super) fn control_plane_error_message(error: &ControlPlaneError) -> &'static str {
    match error {
        ControlPlaneError::Compile(ConfigError::Compile(reason))
            if routing_dependency_invalid(reason) =>
        {
            "routing_dependency_invalid"
        }
        ControlPlaneError::Repository(error) => repository_error_message(error),
        _ => "Console operation rejected",
    }
}

/// Returns a stable, non-sensitive code for a rejected graph mutation. The
/// compiler's full diagnostic remains server-only because it may be derived
/// from opaque transform or credential-bearing configuration.
pub(super) fn routing_dependency_invalid(reason: &str) -> bool {
    matches!(
        reason,
        "model rule references a missing channel group"
            | "model rule references a cross-format channel group"
            | "model rule references a missing channel"
            | "model rule references a cross-format or cross-group channel"
            | "channel references a missing group"
            | "channel and group use different API formats"
            | "channel references a missing or disabled proxy"
            | "channel references a missing or disabled template"
            | "channel references a cross-format template"
    )
}

pub(super) fn repository_error_message(
    error: &crate::persistence::RepositoryError,
) -> &'static str {
    match error {
        crate::persistence::RepositoryError::DefaultApiKeyPolicyRequired => {
            "default_api_key_policy_required"
        }
        crate::persistence::RepositoryError::DefaultApiKeyPolicyDisabled => {
            "default_api_key_policy_disabled"
        }
        crate::persistence::RepositoryError::ApiKeyTargetNotAllowed => "api_key_target_not_allowed",
        crate::persistence::RepositoryError::RoutingDependencyInvalid => {
            "routing_dependency_invalid"
        }
        crate::persistence::RepositoryError::ProviderManagedResource => "provider_managed_resource",
        crate::persistence::RepositoryError::ProtectedUserGroup => "protected_user_group",
        crate::persistence::RepositoryError::ProxyInUse => "proxy_in_use",
        crate::persistence::RepositoryError::CredentialInUse => "credential_in_use",
        crate::persistence::RepositoryError::CannotDeleteSelf => "cannot_delete_self",
        crate::persistence::RepositoryError::LastAdministrator => "last_administrator",
        crate::persistence::RepositoryError::CannotDisableSelf => "cannot_disable_self",
        crate::persistence::RepositoryError::CannotResetSelf => "cannot_reset_self",
        crate::persistence::RepositoryError::TemporaryPasswordUnavailable => {
            "temporary_password_unavailable"
        }
        crate::persistence::RepositoryError::RegistrationInvitationCodeConflict => {
            "registration_invitation_code_conflict"
        }
        _ => "Console operation rejected",
    }
}

pub(super) fn repository_status(error: &crate::persistence::RepositoryError) -> StatusCode {
    match error {
        crate::persistence::RepositoryError::NotFound => StatusCode::NOT_FOUND,
        crate::persistence::RepositoryError::Conflict
        | crate::persistence::RepositoryError::ProviderManagedResource
        | crate::persistence::RepositoryError::ProtectedUserGroup
        | crate::persistence::RepositoryError::ProxyInUse
        | crate::persistence::RepositoryError::CredentialInUse
        | crate::persistence::RepositoryError::CannotDeleteSelf
        | crate::persistence::RepositoryError::LastAdministrator
        | crate::persistence::RepositoryError::CannotDisableSelf
        | crate::persistence::RepositoryError::CannotResetSelf
        | crate::persistence::RepositoryError::RegistrationInvitationCodeConflict => {
            StatusCode::CONFLICT
        }
        crate::persistence::RepositoryError::Validation
        | crate::persistence::RepositoryError::RoutingDependencyInvalid => {
            StatusCode::UNPROCESSABLE_ENTITY
        }
        crate::persistence::RepositoryError::TemporaryPasswordUnavailable => {
            StatusCode::UNPROCESSABLE_ENTITY
        }
        crate::persistence::RepositoryError::DefaultApiKeyPolicyRequired
        | crate::persistence::RepositoryError::DefaultApiKeyPolicyDisabled
        | crate::persistence::RepositoryError::ApiKeyTargetNotAllowed => {
            StatusCode::UNPROCESSABLE_ENTITY
        }
        crate::persistence::RepositoryError::Storage(error) => match error.kind() {
            crate::persistence::StorageFailureKind::Conflict => StatusCode::CONFLICT,
            crate::persistence::StorageFailureKind::InvalidInput => {
                StatusCode::UNPROCESSABLE_ENTITY
            }
            crate::persistence::StorageFailureKind::Internal => StatusCode::INTERNAL_SERVER_ERROR,
        },
        _ => StatusCode::INTERNAL_SERVER_ERROR,
    }
}
