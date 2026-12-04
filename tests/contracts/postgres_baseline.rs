use ai_gateway::persistence::{MIGRATOR, MigrationRunError, run_migrations};

use super::TestDatabase;

#[tokio::test]
async fn concurrent_initialization_and_reopen_leave_one_baseline_and_seed_set() {
    let database = TestDatabase::new_unmigrated().await;
    sqlx::raw_sql(include_str!(
        "../../deploy/postgres/init/001-observability.sql"
    ))
    .execute(&database.pool)
    .await
    .unwrap();
    let (first, second) = tokio::join!(
        run_migrations(&database.pool),
        run_migrations(&database.pool)
    );
    first.unwrap();
    second.unwrap();
    run_migrations(&database.pool).await.unwrap();
    let expected: Vec<(i64, bool, Vec<u8>)> = MIGRATOR
        .iter()
        .map(|migration| {
            assert!(!migration.no_tx);
            (migration.version, true, migration.checksum.to_vec())
        })
        .collect();
    let versions: Vec<i64> = expected.iter().map(|(version, _, _)| *version).collect();
    assert!(!versions.is_empty());
    assert!(versions.windows(2).all(|window| window[0] < window[1]));
    let history: Vec<(i64, bool, Vec<u8>)> =
        sqlx::query_as("SELECT version, success, checksum FROM _sqlx_migrations ORDER BY version")
            .fetch_all(&database.pool)
            .await
            .unwrap();
    assert_eq!(history, expected);
    let roles: Vec<String> =
        sqlx::query_scalar("SELECT system_role FROM user_groups ORDER BY system_role")
            .fetch_all(&database.pool)
            .await
            .unwrap();
    assert_eq!(roles, ["admin", "user"]);

    sqlx::query("UPDATE _sqlx_migrations SET checksum='other-release'")
        .execute(&database.pool)
        .await
        .unwrap();
    assert!(matches!(
        run_migrations(&database.pool).await,
        Err(MigrationRunError::IncompatibleDatabase)
    ));
    let checksum: Vec<u8> =
        sqlx::query_scalar("SELECT checksum FROM _sqlx_migrations WHERE version=1")
            .fetch_one(&database.pool)
            .await
            .unwrap();
    assert_eq!(checksum, b"other-release");
    database.cleanup().await;
}

#[tokio::test]
async fn unrecognized_database_is_not_stamped_or_modified() {
    let database = TestDatabase::new_unmigrated().await;
    sqlx::raw_sql("CREATE SCHEMA other_app; CREATE TABLE other_app.records AS SELECT 42 AS value")
        .execute(&database.pool)
        .await
        .unwrap();
    assert!(matches!(
        run_migrations(&database.pool).await,
        Err(MigrationRunError::IncompatibleDatabase)
    ));
    let state: (i32, bool) = sqlx::query_as(
        "SELECT value, to_regclass('public._sqlx_migrations') IS NULL FROM other_app.records",
    )
    .fetch_one(&database.pool)
    .await
    .unwrap();
    assert_eq!(state, (42, true));
    database.cleanup().await;
}

#[tokio::test]
async fn migration_0003_migrates_legacy_service_tier_multipliers_including_soft_deleted_rows() {
    use ai_gateway::domain::{AdvancedBilling, CompiledAdvancedBilling};

    let database = TestDatabase::new_unmigrated().await;
    sqlx::raw_sql(include_str!(
        "../../deploy/postgres/init/001-observability.sql"
    ))
    .execute(&database.pool)
    .await
    .unwrap();

    // Bootstrap _sqlx_migrations and apply only migrations 1 and 2.
    sqlx::raw_sql(
        "CREATE TABLE _sqlx_migrations (
            version BIGINT PRIMARY KEY,
            description TEXT NOT NULL,
            installed_on TIMESTAMPTZ NOT NULL DEFAULT now(),
            success BOOLEAN NOT NULL,
            checksum BYTEA NOT NULL,
            execution_time BIGINT NOT NULL
        )",
    )
    .execute(&database.pool)
    .await
    .unwrap();
    for migration in MIGRATOR.iter().take(2) {
        sqlx::raw_sql(migration.sql.as_ref())
            .execute(&database.pool)
            .await
            .unwrap();
        sqlx::query(
            "INSERT INTO _sqlx_migrations (version, description, success, checksum, execution_time)
             VALUES ($1, $2, true, $3, 0)",
        )
        .bind(migration.version)
        .bind(migration.description.as_ref())
        .bind(migration.checksum.as_ref())
        .execute(&database.pool)
        .await
        .unwrap();
    }

    let user_id = uuid::Uuid::parse_str("10000000-0000-0000-0000-000000000001").unwrap();
    let m_legacy = uuid::Uuid::parse_str("30000000-0000-0000-0000-000000000011").unwrap();
    let m_existing = uuid::Uuid::parse_str("30000000-0000-0000-0000-000000000012").unwrap();
    let m_empty = uuid::Uuid::parse_str("30000000-0000-0000-0000-000000000013").unwrap();
    let m_deleted = uuid::Uuid::parse_str("30000000-0000-0000-0000-000000000014").unwrap();

    sqlx::query("INSERT INTO users (id, display_name) VALUES ($1, 'User')")
        .bind(user_id)
        .execute(&database.pool)
        .await
        .unwrap();

    for (id, source_id, billing, deleted) in [
        (
            m_legacy,
            "legacy-only",
            serde_json::json!({
                "long_context_tiers": [],
                "request_multipliers": [
                    {"json_pointer": "/service_tier", "value": "priority", "multiplier": "2"},
                    {"json_pointer": "/reasoning/effort", "value": "high", "multiplier": "1.5"}
                ]
            }),
            false,
        ),
        (
            m_existing,
            "existing-tiers",
            serde_json::json!({
                "long_context_tiers": [],
                "request_multipliers": [
                    {"json_pointer": "/service_tier", "value": "priority", "multiplier": "2"},
                    {"json_pointer": "/service_tier", "value": "fast", "multiplier": "2.5"},
                    {"json_pointer": "/service_tier", "value": "auto", "multiplier": "1"},
                    {"json_pointer": "/service_tier", "value": "zero_tier", "multiplier": "0"},
                    {"json_pointer": "/service_tier", "value": "flex", "multiplier": "0.5"}
                ],
                "service_tiers": [
                    {"id": "priority", "enabled": false, "multiplier": "3"}
                ]
            }),
            false,
        ),
        (m_empty, "empty-billing", serde_json::json!({}), false),
        (
            m_deleted,
            "deleted-legacy",
            serde_json::json!({
                "long_context_tiers": [],
                "request_multipliers": [
                    {"json_pointer": "/service_tier", "value": "ultrafast", "multiplier": "6"}
                ]
            }),
            true,
        ),
    ] {
        sqlx::query(
            "INSERT INTO models (
                id, source_model_id, display_name, enabled, price_unit_tokens,
                input_unit_price, cached_input_unit_price, cache_write_unit_price,
                output_unit_price, price_effective_at, advanced_billing, deleted_at, deleted_by
            ) VALUES (
                $1, $2, $2, $3, 1000000, 1, 0, 0, 2, now(), $4,
                CASE WHEN $5 THEN now() ELSE NULL END,
                CASE WHEN $5 THEN $6 ELSE NULL END
            )",
        )
        .bind(id)
        .bind(source_id)
        .bind(!deleted)
        .bind(billing)
        .bind(deleted)
        .bind(user_id)
        .execute(&database.pool)
        .await
        .unwrap();
    }

    // Apply remaining migrations (0003).
    run_migrations(&database.pool).await.unwrap();
    // Re-running is idempotent.
    run_migrations(&database.pool).await.unwrap();

    let legacy_val: serde_json::Value =
        sqlx::query_scalar("SELECT advanced_billing FROM models WHERE id = $1")
            .bind(m_legacy)
            .fetch_one(&database.pool)
            .await
            .unwrap();
    assert_eq!(
        legacy_val["request_multipliers"],
        serde_json::json!([{"json_pointer": "/reasoning/effort", "value": "high", "multiplier": "1.5"}])
    );
    assert_eq!(
        legacy_val["service_tiers"],
        serde_json::json!([{"id": "priority", "enabled": true, "multiplier": "2"}])
    );
    CompiledAdvancedBilling::compile(
        serde_json::from_value::<AdvancedBilling>(legacy_val).unwrap(),
    )
    .unwrap();

    let existing_val: serde_json::Value =
        sqlx::query_scalar("SELECT advanced_billing FROM models WHERE id = $1")
            .bind(m_existing)
            .fetch_one(&database.pool)
            .await
            .unwrap();
    assert_eq!(existing_val["request_multipliers"], serde_json::json!([]));
    assert_eq!(
        existing_val["service_tiers"],
        serde_json::json!([
            {"id": "priority", "enabled": false, "multiplier": "3"},
            {"id": "default", "enabled": true, "multiplier": "1"},
            {"id": "flex", "enabled": true, "multiplier": "0.5"}
        ])
    );
    CompiledAdvancedBilling::compile(
        serde_json::from_value::<AdvancedBilling>(existing_val).unwrap(),
    )
    .unwrap();

    let empty_val: serde_json::Value =
        sqlx::query_scalar("SELECT advanced_billing FROM models WHERE id = $1")
            .bind(m_empty)
            .fetch_one(&database.pool)
            .await
            .unwrap();
    assert_eq!(empty_val, serde_json::json!({}));

    let deleted_val: serde_json::Value =
        sqlx::query_scalar("SELECT advanced_billing FROM models WHERE id = $1")
            .bind(m_deleted)
            .fetch_one(&database.pool)
            .await
            .unwrap();
    assert_eq!(deleted_val["request_multipliers"], serde_json::json!([]));
    assert_eq!(
        deleted_val["service_tiers"],
        serde_json::json!([{"id": "ultrafast", "enabled": true, "multiplier": "6"}])
    );
    CompiledAdvancedBilling::compile(
        serde_json::from_value::<AdvancedBilling>(deleted_val).unwrap(),
    )
    .unwrap();

    // Tombstone trigger was re-enabled and still rejects updates to soft-deleted rows.
    assert!(
        sqlx::query("UPDATE models SET display_name = 'Mutated' WHERE id = $1")
            .bind(m_deleted)
            .execute(&database.pool)
            .await
            .is_err()
    );

    database.cleanup().await;
}
