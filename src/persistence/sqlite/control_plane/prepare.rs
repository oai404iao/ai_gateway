use super::*;

// Prepared control-plane changes
// ---------------------------------------------------------------------------

/// Audit attribution for one prepared change, mirroring the PostgreSQL
/// `Audit` classification.
pub(in crate::persistence::sqlite) enum AuditKind {
    Admin(Uuid),
    SelfService(Uuid),
    System,
    Reload(Uuid),
    None,
}

/// One validated, uncommitted control-plane change. The transaction owns the
/// SQLite write lock, so the value is independent of the repository borrow.
/// Dropping it rolls back; callers must read and validate
/// [`Self::runtime_records`] before committing and publish the compiled
/// snapshot only after `commit` succeeds.
pub struct SqlitePreparedControlPlaneChange {
    transaction: Transaction<'static, Sqlite>,
    mutations: Vec<MutationResult>,
    audit: AuditKind,
}

impl SqlitePreparedControlPlaneChange {
    pub async fn runtime_records(&mut self) -> Result<RuntimeConfigRecords, RepositoryError> {
        SqliteControlPlaneRepository::load_runtime_transaction(&mut self.transaction).await
    }

    pub async fn commit(mut self) -> Result<(Vec<MutationResult>, Uuid), RepositoryError> {
        let correlation_id = Uuid::new_v4();
        for mutation in &self.mutations {
            match self.audit {
                AuditKind::Admin(actor) => {
                    insert_user_audit(
                        &mut self.transaction,
                        actor,
                        "admin",
                        mutation,
                        correlation_id,
                    )
                    .await?
                }
                AuditKind::SelfService(actor) => {
                    insert_user_audit(
                        &mut self.transaction,
                        actor,
                        "user",
                        mutation,
                        correlation_id,
                    )
                    .await?
                }
                AuditKind::System => {
                    insert_system_audit(&mut self.transaction, mutation, correlation_id).await?
                }
                AuditKind::Reload(_) | AuditKind::None => {}
            }
        }
        if let AuditKind::Reload(actor) = self.audit {
            insert_manual_reload_audit(&mut self.transaction, actor, correlation_id).await?;
        }
        self.transaction.commit().await?;
        for mutation in &mut self.mutations {
            mutation.correlation_id = Some(correlation_id);
        }
        Ok((self.mutations, correlation_id))
    }

    /// Rolls the prepared change back while keeping any error the caller
    /// already observed; used when snapshot compilation fails before commit.
    pub async fn rollback(self) -> Result<(), RepositoryError> {
        self.transaction.rollback().await?;
        Ok(())
    }
}

impl SqliteControlPlaneRepository {
    pub(in crate::persistence::sqlite) fn prepared(
        &self,
        transaction: Transaction<'static, Sqlite>,
        mutations: Vec<MutationResult>,
        audit: AuditKind,
    ) -> SqlitePreparedControlPlaneChange {
        SqlitePreparedControlPlaneChange {
            transaction,
            mutations,
            audit,
        }
    }

    pub(in crate::persistence::sqlite) async fn admin_write(
        &self,
        actor: Uuid,
    ) -> Result<Transaction<'static, Sqlite>, RepositoryError> {
        let mut transaction = self.write().await?;
        if !active_admin_exists(&mut transaction, actor).await? {
            return Err(RepositoryError::InvalidActor);
        }
        Ok(transaction)
    }

    pub(super) async fn self_service_write(
        &self,
        actor: Uuid,
    ) -> Result<Transaction<'static, Sqlite>, RepositoryError> {
        let mut transaction = self.write().await?;
        if !active_user_exists(&mut transaction, actor).await? {
            return Err(RepositoryError::InvalidActor);
        }
        Ok(transaction)
    }

    pub async fn verify_active_admin(&self, actor: Uuid) -> Result<(), RepositoryError> {
        self.admin_write(actor).await?.rollback().await?;
        Ok(())
    }

    pub async fn prepare_manual_reload(
        &self,
        actor: Uuid,
    ) -> Result<SqlitePreparedControlPlaneChange, RepositoryError> {
        let transaction = self.admin_write(actor).await?;
        Ok(self.prepared(transaction, Vec::new(), AuditKind::Reload(actor)))
    }

    pub async fn prepare_user_settings(
        &self,
        user_id: Uuid,
        input: UserSettingsInput,
    ) -> Result<(UserSettingsView, SqlitePreparedControlPlaneChange), RepositoryError> {
        let mut transaction = self.write().await?;
        let settings = update_user_settings(&mut transaction, user_id, input)
            .await?
            .ok_or(RepositoryError::NotFound)?;
        Ok((
            settings,
            self.prepared(transaction, Vec::new(), AuditKind::None),
        ))
    }

    pub async fn prepare_mutation(
        &self,
        actor: Uuid,
        mutation: ControlPlaneMutation,
    ) -> Result<SqlitePreparedControlPlaneChange, RepositoryError> {
        let mut transaction = self.admin_write(actor).await?;
        let result = apply_control_plane_mutation(&mut transaction, mutation).await?;
        Ok(self.prepared(transaction, vec![result], AuditKind::Admin(actor)))
    }

    pub(crate) async fn prepare_model_onboarding(
        &self,
        actor: Uuid,
        input: crate::persistence::ModelOnboardingInput<ModelsDevModel>,
    ) -> Result<(Uuid, SqlitePreparedControlPlaneChange), RepositoryError> {
        use crate::persistence::{
            OnboardingModel, StorageError, model_onboarding::route_mutations, sqlite_load,
        };
        let mut tx = self.admin_write(actor).await?;
        let mut results = Vec::new();
        let model_id = match input.model {
            OnboardingModel::Existing { id, updated_at } => {
                let current: Option<SqliteTimestamp> = sqlx::query_scalar(
                    "SELECT updated_at FROM models WHERE id=? AND deleted_at IS NULL",
                )
                .bind(SqliteUuid(id))
                .fetch_optional(&mut *tx)
                .await?;
                if current.map(|t| t.0) != Some(updated_at) {
                    return Err(RepositoryError::Conflict);
                }
                id
            }
            OnboardingModel::Create(model) => {
                let result = apply_control_plane_mutation(
                    &mut tx,
                    ControlPlaneMutation::CreateModel(*model),
                )
                .await
                .map_err(StorageError::create_only)?;
                let id = result.id;
                results.push(result);
                id
            }
            OnboardingModel::Catalog(model) => {
                let result = import_model(&mut tx, model, Utc::now())
                    .await
                    .map_err(StorageError::create_only)?;
                let id = result.id;
                results.push(result);
                id
            }
        };
        let profile: Option<SqliteUuid> =
            sqlx::query_scalar("SELECT id FROM model_routing_profiles WHERE model_id=?")
                .bind(SqliteUuid(model_id))
                .fetch_optional(&mut *tx)
                .await?;
        let profile_id = if let Some(id) = profile {
            id.0
        } else {
            let result = apply_control_plane_mutation(
                &mut tx,
                ControlPlaneMutation::CreateRule(ModelRuleCreateInput { model_id }),
            )
            .await?;
            let id = result.id;
            results.push(result);
            id
        };
        let topology = sqlite_load(&mut tx).await?;
        let additions = route_mutations(profile_id, input.operations, &topology)?;
        for (id, (mut version, names)) in additions.registrations {
            for name in names {
                let input = crate::persistence::model_onboarding::register_model(id, version, name);
                let updates = update_channels_batch(&mut tx, input).await?;
                if let Some(last) = updates.last() {
                    version = last.updated_at;
                }
                results.extend(updates);
            }
        }
        for rule in additions.rules {
            results.push(
                crate::persistence::upstream_topology::rules::sqlite_append(&mut tx, rule).await?,
            );
        }
        Ok((
            model_id,
            self.prepared(tx, results, AuditKind::Admin(actor)),
        ))
    }

    pub async fn prepare_channels_batch(
        &self,
        actor: Uuid,
        input: ChannelBatchUpdateInput,
    ) -> Result<SqlitePreparedControlPlaneChange, RepositoryError> {
        let mut transaction = self.admin_write(actor).await?;
        let results = update_channels_batch(&mut transaction, input).await?;
        Ok(self.prepared(transaction, results, AuditKind::Admin(actor)))
    }

    pub async fn prepare_users_batch(
        &self,
        actor: Uuid,
        input: UserBatchUpdateInput,
    ) -> Result<SqlitePreparedControlPlaneChange, RepositoryError> {
        let mut transaction = self.admin_write(actor).await?;
        let results = update_users_batch(&mut transaction, actor, input).await?;
        Ok(self.prepared(transaction, results, AuditKind::Admin(actor)))
    }

    pub async fn prepare_own_api_key_create(
        &self,
        actor: Uuid,
        input: SelfApiKeyCreate,
    ) -> Result<SqlitePreparedControlPlaneChange, RepositoryError> {
        let mut transaction = self.self_service_write(actor).await?;
        let result = create_own_api_key(&mut transaction, actor, input).await?;
        Ok(self.prepared(transaction, vec![result], AuditKind::SelfService(actor)))
    }

    pub async fn prepare_own_api_key_update(
        &self,
        actor: Uuid,
        id: Uuid,
        input: SelfApiKeyUpdate,
        expected_updated_at: DateTime<Utc>,
    ) -> Result<SqlitePreparedControlPlaneChange, RepositoryError> {
        let mut transaction = self.self_service_write(actor).await?;
        let result =
            update_own_api_key(&mut transaction, actor, id, input, expected_updated_at).await?;
        Ok(self.prepared(transaction, vec![result], AuditKind::SelfService(actor)))
    }

    pub async fn prepare_own_api_key_revoke(
        &self,
        actor: Uuid,
        id: Uuid,
        reason: String,
    ) -> Result<SqlitePreparedControlPlaneChange, RepositoryError> {
        let mut transaction = self.self_service_write(actor).await?;
        let result = revoke_own_api_key(&mut transaction, actor, id, reason).await?;
        Ok(self.prepared(transaction, vec![result], AuditKind::SelfService(actor)))
    }

    pub async fn prepare_own_api_key_delete(
        &self,
        actor: Uuid,
        id: Uuid,
        expected_updated_at: DateTime<Utc>,
    ) -> Result<SqlitePreparedControlPlaneChange, RepositoryError> {
        let mut transaction = self.self_service_write(actor).await?;
        let result = delete_own_api_key(&mut transaction, actor, id, expected_updated_at).await?;
        Ok(self.prepared(transaction, vec![result], AuditKind::SelfService(actor)))
    }

    pub async fn prepare_catalog_models(
        &self,
        actor: Uuid,
        inputs: Vec<crate::persistence::SyncedModelInput>,
    ) -> Result<SqlitePreparedControlPlaneChange, RepositoryError> {
        let mut transaction = self.admin_write(actor).await?;
        let results = apply_catalog_models(&mut transaction, inputs).await?;
        Ok(self.prepared(transaction, results, AuditKind::Admin(actor)))
    }

    pub async fn prepare_channel_disable(
        &self,
        channel_id: Uuid,
        trigger: &AutomaticDisableTrigger,
    ) -> Result<Option<SqlitePreparedControlPlaneChange>, RepositoryError> {
        let mut transaction = self.write().await?;
        let Some(result) =
            automatically_disable_channel(&mut transaction, channel_id, trigger).await?
        else {
            transaction.commit().await?;
            return Ok(None);
        };
        Ok(Some(self.prepared(
            transaction,
            vec![result],
            AuditKind::System,
        )))
    }

    pub async fn prepare_channel_recovery(
        &self,
        channel_id: Uuid,
    ) -> Result<Option<SqlitePreparedControlPlaneChange>, RepositoryError> {
        let mut transaction = self.write().await?;
        let Some(result) = automatically_recover_channel(&mut transaction, channel_id).await?
        else {
            transaction.commit().await?;
            return Ok(None);
        };
        Ok(Some(self.prepared(
            transaction,
            vec![result],
            AuditKind::System,
        )))
    }
}

pub(super) async fn active_user_exists(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
) -> Result<bool, RepositoryError> {
    Ok(sqlx::query_scalar::<_, bool>(
        "SELECT EXISTS(SELECT 1 FROM users \
         WHERE id=? AND status='active' AND deleted_at IS NULL)",
    )
    .bind(SqliteUuid(id))
    .fetch_one(&mut **transaction)
    .await?)
}

pub(super) async fn active_admin_exists(
    transaction: &mut Transaction<'static, Sqlite>,
    id: Uuid,
) -> Result<bool, RepositoryError> {
    Ok(sqlx::query_scalar::<_, bool>(
        "SELECT EXISTS(SELECT 1 FROM users \
         WHERE id=? AND status='active' AND role='admin' AND deleted_at IS NULL)",
    )
    .bind(SqliteUuid(id))
    .fetch_one(&mut **transaction)
    .await?)
}

pub(super) async fn update_user_settings(
    transaction: &mut Transaction<'static, Sqlite>,
    user_id: Uuid,
    input: UserSettingsInput,
) -> Result<Option<UserSettingsView>, RepositoryError> {
    let row = sqlx::query_as::<_, UserSettingsRow>(
        "UPDATE users SET websocket_enabled=?,updated_at=ag_now() \
         WHERE id=? AND status='active' AND deleted_at IS NULL \
         RETURNING websocket_enabled,updated_at",
    )
    .bind(input.websocket_enabled)
    .bind(SqliteUuid(user_id))
    .fetch_optional(&mut **transaction)
    .await?;
    Ok(row.map(UserSettingsRow::into_view))
}

// ---------------------------------------------------------------------------
// Audit projections
// ---------------------------------------------------------------------------

pub(in crate::persistence::sqlite) async fn insert_user_audit(
    transaction: &mut Transaction<'_, Sqlite>,
    actor: Uuid,
    actor_role: &str,
    mutation: &MutationResult,
    correlation_id: Uuid,
) -> Result<(), RepositoryError> {
    sqlx::query(
        "INSERT INTO audit_logs \
         (id,actor_user_id,actor_type,actor_role,action,object_type,object_id, \
          before_redacted,after_redacted,correlation_id,reason) \
         VALUES (?,?,'user',?,?,?,?,?,?,?,?)",
    )
    .bind(SqliteUuid(Uuid::new_v4()))
    .bind(SqliteUuid(actor))
    .bind(actor_role)
    .bind(mutation.action)
    .bind(mutation.object_type)
    .bind(SqliteUuid(mutation.id))
    .bind(value_to_text(&mutation.before_redacted)?)
    .bind(value_to_text(&mutation.after_redacted)?)
    .bind(correlation_id.to_string())
    .bind(&mutation.reason)
    .execute(&mut **transaction)
    .await?;
    Ok(())
}

pub(super) async fn insert_system_audit(
    transaction: &mut Transaction<'static, Sqlite>,
    mutation: &MutationResult,
    correlation_id: Uuid,
) -> Result<(), RepositoryError> {
    sqlx::query(
        "INSERT INTO audit_logs \
         (id,actor_type,action,object_type,object_id,before_redacted,after_redacted, \
          correlation_id,reason) \
         VALUES (?,'system',?,?,?,?,?,?,?)",
    )
    .bind(SqliteUuid(Uuid::new_v4()))
    .bind(mutation.action)
    .bind(mutation.object_type)
    .bind(SqliteUuid(mutation.id))
    .bind(value_to_text(&mutation.before_redacted)?)
    .bind(value_to_text(&mutation.after_redacted)?)
    .bind(correlation_id.to_string())
    .bind(&mutation.reason)
    .execute(&mut **transaction)
    .await?;
    Ok(())
}

pub(super) async fn insert_manual_reload_audit(
    transaction: &mut Transaction<'static, Sqlite>,
    actor: Uuid,
    correlation_id: Uuid,
) -> Result<(), RepositoryError> {
    sqlx::query(
        "INSERT INTO audit_logs \
         (id,actor_user_id,actor_type,actor_role,action,object_type,object_id, \
          before_redacted,after_redacted,correlation_id) \
         VALUES (?,?,'user','admin','reload','runtime_config',?,?,?,?)",
    )
    .bind(SqliteUuid(Uuid::new_v4()))
    .bind(SqliteUuid(actor))
    .bind(SqliteUuid(Uuid::nil()))
    .bind("{}")
    .bind("{}")
    .bind(correlation_id.to_string())
    .execute(&mut **transaction)
    .await?;
    Ok(())
}
