use super::*;

impl SqliteControlPlaneRepository {
    pub async fn routing_profiles(
        &self,
    ) -> Result<
        Vec<crate::persistence::upstream_topology::profiles::RoutingProfileView>,
        RepositoryError,
    > {
        let mut connection = self.read().await?;
        crate::persistence::upstream_topology::profiles::sqlite(&mut connection).await
    }

    pub async fn topology(
        &self,
    ) -> Result<crate::persistence::UpstreamTopologyRecords, RepositoryError> {
        let mut connection = self.read().await?;
        let mut transaction = connection.begin().await?;
        let topology = crate::persistence::upstream_topology::sqlite_load(&mut transaction).await?;
        transaction.commit().await?;
        Ok(topology)
    }

    pub async fn upstream_credentials(
        &self,
    ) -> Result<Vec<crate::persistence::UpstreamCredentialView>, RepositoryError> {
        let mut connection = self.read().await?;
        let mut tx = connection.begin().await?;
        let records = crate::persistence::sqlite::upstream_credentials::records(&mut tx).await?;
        let bindings = crate::persistence::sqlite::upstream_credentials::bindings(&mut tx).await?;
        tx.commit().await?;
        Ok(records
            .iter()
            .filter(|record| record.deleted_at.is_none())
            .map(|record| record.view(&bindings))
            .collect())
    }

    pub async fn upstream_credential_detail(
        &self,
        id: Uuid,
    ) -> Result<Option<crate::persistence::UpstreamCredentialDetail>, RepositoryError> {
        let mut connection = self.read().await?;
        let mut tx = connection.begin().await?;
        let record = crate::persistence::sqlite::upstream_credentials::records(&mut tx)
            .await?
            .into_iter()
            .find(|record| record.id == id && record.deleted_at.is_none());
        let bindings = crate::persistence::sqlite::upstream_credentials::bindings(&mut tx).await?;
        tx.commit().await?;
        Ok(
            record.map(|record| crate::persistence::UpstreamCredentialDetail {
                credential: record.view(&bindings),
                secret: record.secret,
            }),
        )
    }

    #[must_use]
    pub fn new(database: Arc<SqliteDatabase>) -> Self {
        Self { database }
    }

    pub(crate) async fn read(&self) -> Result<PoolConnection<Sqlite>, RepositoryError> {
        self.database.acquire_read().await.map_err(open_failure)
    }

    pub(crate) async fn write(&self) -> Result<Transaction<'static, Sqlite>, RepositoryError> {
        self.database.begin_write().await.map_err(open_failure)
    }

    /// Reads control-plane records from one read snapshot.
    pub async fn load(&self) -> Result<ControlPlaneRecords, RepositoryError> {
        let mut connection = self.read().await?;
        let mut transaction = connection.begin().await?;
        let records = Self::load_transaction(&mut transaction).await?;
        transaction.commit().await?;
        Ok(records)
    }

    /// Loads every record needed to build one coherent data-plane snapshot.
    pub async fn load_runtime(&self) -> Result<RuntimeConfigRecords, RepositoryError> {
        let mut connection = self.read().await?;
        let mut transaction = connection.begin().await?;
        let records = Self::load_runtime_transaction(&mut transaction).await?;
        transaction.commit().await?;
        Ok(records)
    }

    pub(super) async fn load_runtime_transaction(
        transaction: &mut Transaction<'_, Sqlite>,
    ) -> Result<RuntimeConfigRecords, RepositoryError> {
        let control_plane = Self::load_transaction(transaction).await?;
        let system_settings = Self::load_system_settings_transaction(transaction).await?;
        Ok(RuntimeConfigRecords {
            plugin_records: crate::persistence::plugins::sqlite::load(transaction).await?,
            control_plane,
            system_settings,
        })
    }

    pub(super) async fn load_transaction(
        transaction: &mut Transaction<'_, Sqlite>,
    ) -> Result<ControlPlaneRecords, RepositoryError> {
        crate::persistence::upstream_topology::sqlite_load_control_plane(transaction).await
    }

    pub(super) async fn load_system_settings_transaction(
        transaction: &mut Transaction<'_, Sqlite>,
    ) -> Result<SystemSettingsRecord, RepositoryError> {
        let row = sqlx::query_as::<_, SystemSettingsRow>(
            "SELECT setting_key,value,updated_at FROM system_settings WHERE setting_key=?",
        )
        .bind(FORWARDING_SETTINGS_KEY)
        .fetch_optional(&mut **transaction)
        .await?
        .ok_or(RepositoryError::NotFound)?;
        row.into_record()
    }
}

/// The SQLite opener reports closed, fenced, or ownership failures as
/// configuration errors; callers treat them as internal storage failures.
pub(super) fn open_failure(error: SqliteOpenError) -> RepositoryError {
    RepositoryError::from(sqlx::Error::Configuration(Box::new(error)))
}

pub(super) fn normalize_numeric(value: Decimal, scale: u32) -> Decimal {
    value.round_dp_with_strategy(scale, RoundingStrategy::MidpointAwayFromZero)
}

pub(super) fn amount_24_8(value: Decimal) -> Result<SqliteAmount, RepositoryError> {
    SqliteAmount::new(normalize_numeric(value, 8)).map_err(|_| RepositoryError::Validation)
}

pub(super) fn amount_24_12(value: Decimal) -> Result<SqliteUnitPrice, RepositoryError> {
    SqliteUnitPrice::new(normalize_numeric(value, 12)).map_err(|_| RepositoryError::Validation)
}

/// PostgreSQL renders `numeric` as a JSON number when an audit object is built
/// in SQL; `rust_decimal` would serialize it as a JSON string instead.
pub(super) fn json_decimal(value: Decimal) -> Value {
    serde_json::from_str(&value.to_string()).unwrap_or(Value::Null)
}

pub(super) fn json_option_decimal(value: Option<Decimal>) -> Value {
    value.map_or(Value::Null, json_decimal)
}

/// Mirrors the PostgreSQL audit projection of a proxy URL: drop userinfo and
/// everything from the first query or fragment delimiter.
pub(super) fn audit_proxy_url(value: &str) -> String {
    let without_userinfo = Regex::new(r"^([^:/?#]+://)[^/?#]*@")
        .expect("static proxy userinfo pattern")
        .replace(value, "$1");
    Regex::new(r"[?#].*$")
        .expect("static proxy delimiter pattern")
        .replace(&without_userinfo, "")
        .into_owned()
}

pub(super) fn json_text<T: serde::Serialize>(value: &T) -> Result<String, RepositoryError> {
    serde_json::to_string(value).map_err(|_| RepositoryError::Validation)
}

pub(super) fn value_to_text(value: &Value) -> Result<String, RepositoryError> {
    serde_json::to_string(value).map_err(|_| RepositoryError::Validation)
}

pub(super) fn parse_json(text: &str) -> Result<Value, RepositoryError> {
    serde_json::from_str(text).map_err(|_| RepositoryError::Validation)
}

// ---------------------------------------------------------------------------
// Row mapping
// ---------------------------------------------------------------------------

/// JSON columns are read as TEXT and parsed explicitly so schema validity is
/// enforced by the database rather than assumed by the driver.
pub(super) fn json_column(text: &str) -> Result<Value, RepositoryError> {
    parse_json(text)
}

pub(super) fn json_column_optional(text: Option<String>) -> Result<Option<Value>, RepositoryError> {
    text.map(|value| parse_json(&value)).transpose()
}

pub(super) fn string_list(text: &str) -> Result<Vec<String>, RepositoryError> {
    serde_json::from_str(text).map_err(|_| RepositoryError::Validation)
}

pub(super) fn uuid_list(text: &str) -> Result<Vec<Uuid>, RepositoryError> {
    serde_json::from_str(text).map_err(|_| RepositoryError::Validation)
}

#[derive(FromRow)]
pub(super) struct ProxyRecordRow {
    pub(super) id: SqliteUuid,
    pub(super) name: String,
    pub(super) proxy_url: String,
    pub(super) username: Option<String>,
    pub(super) password: Option<String>,
    pub(super) no_proxy_hosts: String,
    pub(super) enabled: bool,
}

impl ProxyRecordRow {
    pub(super) fn into_record(self) -> Result<ProxyRecord, RepositoryError> {
        Ok(ProxyRecord {
            id: self.id.0,
            name: self.name,
            proxy_url: self.proxy_url,
            username: self.username,
            password: self.password,
            no_proxy_hosts: string_list(&self.no_proxy_hosts)?,
            enabled: self.enabled,
        })
    }
}

#[derive(FromRow)]
pub(super) struct SystemSettingsRow {
    pub(super) setting_key: String,
    pub(super) value: String,
    pub(super) updated_at: SqliteTimestamp,
}

impl SystemSettingsRow {
    pub(super) fn into_record(self) -> Result<SystemSettingsRecord, RepositoryError> {
        Ok(SystemSettingsRecord {
            setting_key: self.setting_key,
            value: parse_json(&self.value)?,
            updated_at: self.updated_at.0,
        })
    }
}

// ---------------------------------------------------------------------------
// Console reads
// ---------------------------------------------------------------------------

macro_rules! admin_resource {
    ($list:ident, $detail:ident, $row:ident, $view:ty, $select:literal, $list_tail:literal, $detail_tail:literal) => {
        pub async fn $list(&self) -> Result<Vec<$view>, RepositoryError> {
            sqlx::query_as::<_, $row>(concat!($select, $list_tail))
                .fetch_all(&mut *self.read().await?)
                .await?
                .into_iter()
                .map($row::into_view)
                .collect()
        }

        pub async fn $detail(&self, id: Uuid) -> Result<Option<$view>, RepositoryError> {
            sqlx::query_as::<_, $row>(concat!($select, $detail_tail))
                .bind(SqliteUuid(id))
                .fetch_optional(&mut *self.read().await?)
                .await?
                .map($row::into_view)
                .transpose()
        }
    };
}

pub(super) const ADMIN_USER_COLUMNS: &str = "u.id,u.email,u.display_name,u.role,u.status, \
                    (u.password_hash IS NULL AND u.email IS NOT NULL \
                     AND u.status IN ('invited','suspended','disabled')) AS can_reissue_invitation, \
                    u.password_change_required,u.temporary_password_expires_at,u.user_group_id, \
                    u.default_api_key_policy_id, \
                    COALESCE(u.default_api_key_policy_id,g.default_api_key_policy_id) \
                        AS effective_api_key_policy_id, \
                    u.websocket_enabled,u.balance_amount,u.created_at,u.updated_at";
pub(super) const ADMIN_USER_FROM: &str = "FROM users AS u \
             JOIN user_groups AS g ON g.id=u.user_group_id AND g.deleted_at IS NULL \
             WHERE u.is_system=0 AND u.deleted_at IS NULL";

pub(super) fn filtered_admin_users(
    columns: &str,
    filter: &UserListFilter,
    pattern: Option<&str>,
) -> QueryBuilder<Sqlite> {
    let mut query = QueryBuilder::new(format!("SELECT {columns} {ADMIN_USER_FROM}"));
    if let Some(role) = filter.role {
        query.push(" AND u.role = ").push_bind(role.as_str());
    }
    if let Some(status) = &filter.status {
        query.push(" AND u.status = ").push_bind(status.clone());
    }
    if let Some(group_id) = filter.user_group_id {
        query
            .push(" AND u.user_group_id = ")
            .push_bind(SqliteUuid(group_id));
    }
    push_search(&mut query, pattern, &["u.email", "u.display_name"]);
    query
}

pub(super) const ADMIN_API_KEY_COLUMNS: &str = "k.id,k.user_id,u.status AS user_status,k.name,k.secret_value AS secret,k.status, \
                    k.expires_at,k.permissions,k.allowed_group_ids, \
                    k.allowed_channel_ids,k.requests_per_minute,k.max_concurrent_requests, \
                    k.quota_limit_amount,k.quota_used_amount,k.created_at,k.updated_at";
pub(super) const ADMIN_API_KEY_FROM: &str = "FROM api_keys AS k \
             JOIN users AS u ON u.id=k.user_id \
             WHERE k.is_system=0 AND k.deleted_at IS NULL AND u.deleted_at IS NULL";

pub(super) fn filtered_admin_api_keys(
    columns: &str,
    user_id: Option<Uuid>,
    status: Option<&str>,
    pattern: Option<&str>,
) -> QueryBuilder<Sqlite> {
    let mut query = QueryBuilder::new(format!("SELECT {columns} {ADMIN_API_KEY_FROM}"));
    if let Some(user_id) = user_id {
        query
            .push(" AND k.user_id = ")
            .push_bind(SqliteUuid(user_id));
    }
    if let Some(status) = status {
        query.push(" AND k.status = ").push_bind(status.to_owned());
    }
    push_search(
        &mut query,
        pattern,
        &["k.name", "u.email", "u.display_name"],
    );
    query
}

pub(super) const AUDIT_LOG_COLUMNS: &str = "id,occurred_at,actor_user_id,actor_type,actor_role,action,object_type,object_id, \
                    before_redacted,after_redacted,correlation_id,reason";

pub(super) const OWN_API_KEY_COLUMNS: &str = "id,name,secret_value AS secret,status,expires_at, \
                    permissions,allowed_group_ids,allowed_channel_ids,requests_per_minute, \
                    max_concurrent_requests,quota_limit_amount,quota_used_amount,created_at,updated_at";

pub(super) fn filtered_own_api_keys(
    columns: &str,
    user_id: Uuid,
    status: Option<&str>,
    pattern: Option<&str>,
) -> QueryBuilder<Sqlite> {
    let mut query = QueryBuilder::new(format!(
        "SELECT {columns} FROM api_keys AS k WHERE k.is_system=0 AND k.deleted_at IS NULL AND k.user_id = "
    ));
    query.push_bind(SqliteUuid(user_id));
    if let Some(status) = status {
        query.push(" AND k.status = ").push_bind(status.to_owned());
    }
    push_search(&mut query, pattern, &["k.name"]);
    query
}

pub(super) fn push_search(
    query: &mut QueryBuilder<Sqlite>,
    pattern: Option<&str>,
    columns: &[&str],
) {
    if let Some(pattern) = pattern {
        query.push(" AND (");
        let mut terms = query.separated(" OR ");
        for column in columns {
            terms
                .push(format!("LOWER({column}) LIKE LOWER("))
                .push_bind_unseparated(pattern.to_owned())
                .push_unseparated(") ESCAPE '\\'");
        }
        terms.push_unseparated(")");
    }
}
