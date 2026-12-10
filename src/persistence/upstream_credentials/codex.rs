//! Codex authentication identity lifecycle, independent of channel topology.

use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::{domain::CredentialTarget, persistence::RepositoryError};

pub(crate) struct OauthIdentityCreate<'a> {
    pub plugin_id: &'a str,
    pub credential_id: Uuid,
    pub label: &'a str,
    pub target: &'a CredentialTarget,
    pub enabled: bool,
}

fn oauth_kind(plugin_id: &str) -> &'static str {
    if plugin_id == "codex" {
        "codex_oauth"
    } else {
        "host_oauth"
    }
}

pub(crate) async fn pg_create(
    transaction: &mut Transaction<'_, Postgres>,
    input: OauthIdentityCreate<'_>,
) -> Result<(), RepositoryError> {
    sqlx::query(
        "INSERT INTO upstream_credentials(id,name,kind,enabled,allowed_base_urls,connector_kind)
         VALUES ($1,$2,$3,$4,$5,$6)",
    )
    .bind(input.credential_id)
    .bind(input.label.trim())
    .bind(oauth_kind(input.plugin_id))
    .bind(input.enabled)
    .bind(sqlx::types::Json(vec![input.target.as_str()]))
    .bind(input.plugin_id)
    .execute(&mut **transaction)
    .await?;
    Ok(())
}

#[cfg(feature = "sqlite-backend")]
pub(crate) async fn sqlite_create(
    transaction: &mut Transaction<'_, sqlx::Sqlite>,
    input: OauthIdentityCreate<'_>,
) -> Result<(), RepositoryError> {
    use crate::persistence::sqlite::SqliteUuid;
    sqlx::query(
        "INSERT INTO upstream_credentials(id,name,kind,enabled,allowed_base_urls,connector_kind)
         VALUES (?,?,?,?,?,?)",
    )
    .bind(SqliteUuid(input.credential_id))
    .bind(input.label.trim())
    .bind(oauth_kind(input.plugin_id))
    .bind(input.enabled)
    .bind(sqlx::types::Json(vec![input.target.as_str()]))
    .bind(input.plugin_id)
    .execute(&mut **transaction)
    .await?;
    Ok(())
}

pub(crate) async fn pg_reconfigure(
    transaction: &mut Transaction<'_, Postgres>,
    plugin_id: &str,
    credential_id: Uuid,
    label: &str,
    proxy_id: Option<Uuid>,
) -> Result<(), RepositoryError> {
    sqlx::query("UPDATE upstream_credentials SET name=$2 WHERE id=$1 AND connector_kind=$3 AND deleted_at IS NULL")
        .bind(credential_id)
        .bind(label.trim())
        .bind(plugin_id)
        .execute(&mut **transaction)
        .await?;
    sqlx::query(
        "UPDATE codex_oauth_credentials SET proxy_id=$2 WHERE channel_id=$1 AND plugin_id=$3 AND deleted_at IS NULL",
    )
    .bind(credential_id)
    .bind(proxy_id)
    .bind(plugin_id)
    .execute(&mut **transaction)
    .await?;
    Ok(())
}

#[cfg(feature = "sqlite-backend")]
pub(crate) async fn sqlite_reconfigure(
    transaction: &mut Transaction<'_, sqlx::Sqlite>,
    plugin_id: &str,
    credential_id: Uuid,
    label: &str,
    proxy_id: Option<Uuid>,
) -> Result<(), RepositoryError> {
    use crate::persistence::sqlite::SqliteUuid;
    sqlx::query("UPDATE upstream_credentials SET name=?,updated_at=ag_now() WHERE id=? AND connector_kind=? AND deleted_at IS NULL")
        .bind(label.trim()).bind(SqliteUuid(credential_id)).bind(plugin_id).execute(&mut **transaction).await?;
    sqlx::query("UPDATE codex_oauth_credentials SET proxy_id=?,updated_at=ag_now() WHERE channel_id=? AND plugin_id=? AND deleted_at IS NULL")
        .bind(proxy_id.map(SqliteUuid)).bind(SqliteUuid(credential_id)).bind(plugin_id).execute(&mut **transaction).await?;
    Ok(())
}

pub(crate) async fn pg_update_credential_lifecycle(
    transaction: &mut Transaction<'_, Postgres>,
    plugin_id: &str,
    credential_id: Uuid,
    enabled: bool,
    rotate: bool,
) -> Result<(), RepositoryError> {
    let changed = sqlx::query(
        "UPDATE upstream_credentials SET enabled=$2,
         revision=CASE WHEN $3 OR enabled IS DISTINCT FROM $2 THEN gen_random_uuid() ELSE revision END
         WHERE id=$1 AND kind IN ('codex_oauth','host_oauth') AND connector_kind=$4 AND deleted_at IS NULL",
    )
    .bind(credential_id).bind(enabled).bind(rotate).bind(plugin_id)
    .execute(&mut **transaction).await?.rows_affected();
    if changed != 1 {
        return Err(RepositoryError::NotFound);
    }
    Ok(())
}

#[cfg(feature = "sqlite-backend")]
pub(crate) async fn sqlite_update_credential_lifecycle(
    transaction: &mut Transaction<'_, sqlx::Sqlite>,
    plugin_id: &str,
    credential_id: Uuid,
    enabled: bool,
    rotate: bool,
) -> Result<(), RepositoryError> {
    use crate::persistence::sqlite::SqliteUuid;
    let changed = sqlx::query(
        "UPDATE upstream_credentials SET enabled=?2,updated_at=ag_now(),
         revision=CASE WHEN ?3 OR enabled IS NOT ?2 THEN ag_md5_uuid(hex(randomblob(32))) ELSE revision END
         WHERE id=?1 AND kind IN ('codex_oauth','host_oauth') AND connector_kind=?4 AND deleted_at IS NULL",
    )
    .bind(SqliteUuid(credential_id)).bind(enabled).bind(rotate).bind(plugin_id)
    .execute(&mut **transaction).await?.rows_affected();
    if changed != 1 {
        return Err(RepositoryError::NotFound);
    }
    Ok(())
}

pub(crate) async fn pg_delete(
    transaction: &mut Transaction<'_, Postgres>,
    plugin_id: &str,
    credential_id: Uuid,
) -> Result<(), RepositoryError> {
    let bound: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM upstream_channels WHERE credential_id=$1 AND deleted_at IS NULL)",
    ).bind(credential_id).fetch_one(&mut **transaction).await?;
    if bound {
        return Err(RepositoryError::RoutingDependencyInvalid);
    }
    sqlx::query(
        "UPDATE upstream_credentials SET enabled=false,deleted_at=now(),revision=gen_random_uuid()
         WHERE id=$1 AND kind IN ('codex_oauth','host_oauth') AND connector_kind=$2 AND deleted_at IS NULL",
    )
    .bind(credential_id)
    .bind(plugin_id)
    .execute(&mut **transaction)
    .await?;
    Ok(())
}

#[cfg(feature = "sqlite-backend")]
pub(crate) async fn sqlite_delete(
    transaction: &mut Transaction<'_, sqlx::Sqlite>,
    plugin_id: &str,
    credential_id: Uuid,
) -> Result<(), RepositoryError> {
    use crate::persistence::sqlite::SqliteUuid;
    let bound: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM upstream_channels WHERE credential_id=? AND deleted_at IS NULL)",
    ).bind(SqliteUuid(credential_id)).fetch_one(&mut **transaction).await?;
    if bound {
        return Err(RepositoryError::RoutingDependencyInvalid);
    }
    sqlx::query(
        "UPDATE upstream_credentials SET enabled=0,deleted_at=ag_now(),updated_at=ag_now(),
         revision=ag_md5_uuid(hex(randomblob(32)))
         WHERE id=? AND kind IN ('codex_oauth','host_oauth') AND connector_kind=? AND deleted_at IS NULL",
    )
    .bind(SqliteUuid(credential_id))
    .bind(plugin_id)
    .execute(&mut **transaction)
    .await?;
    Ok(())
}

pub(crate) async fn pg_check_target(
    transaction: &mut Transaction<'_, Postgres>,
    credential_id: Uuid,
    target: &CredentialTarget,
) -> Result<(), RepositoryError> {
    let matches = sqlx::query_scalar::<_, bool>(
        "SELECT EXISTS(SELECT 1 FROM upstream_credentials
         WHERE id=$1 AND allowed_base_urls @> jsonb_build_array($2::text))",
    )
    .bind(credential_id)
    .bind(target.as_str())
    .fetch_one(&mut **transaction)
    .await?;
    if !matches {
        return Err(RepositoryError::Validation);
    }
    Ok(())
}

#[cfg(feature = "sqlite-backend")]
pub(crate) async fn sqlite_check_target(
    transaction: &mut Transaction<'_, sqlx::Sqlite>,
    credential_id: Uuid,
    target: &CredentialTarget,
) -> Result<(), RepositoryError> {
    use crate::persistence::sqlite::SqliteUuid;
    let matches = sqlx::query_scalar::<_, bool>(
        "SELECT EXISTS(SELECT 1 FROM upstream_credentials u, json_each(u.allowed_base_urls)
         WHERE u.id=? AND json_each.value=?)",
    )
    .bind(SqliteUuid(credential_id))
    .bind(target.as_str())
    .fetch_one(&mut **transaction)
    .await?;
    if !matches {
        return Err(RepositoryError::Validation);
    }
    Ok(())
}
