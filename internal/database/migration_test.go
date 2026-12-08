package database

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	migrate "github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/sqlite"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLatestEmbeddedMigrationVersion(t *testing.T) {
	t.Parallel()

	latest, err := latestEmbeddedMigrationVersion()
	require.NoError(t, err)
	require.Greater(t, latest, 0, "must find at least one embedded up migration")

	// A freshly opened service must migrate forward to the latest embedded
	// version — this links the embedded fileset to the runtime behaviour
	// without hardcoding a magic version number.
	dbPath := filepath.Join(t.TempDir(), "latest-embedded.db")
	db, err := NewService(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	sqlDB, err := db.db.DB()
	require.NoError(t, err)
	version, dirty, err := migrationState(sqlDB)
	require.NoError(t, err)
	assert.Equal(t, uint(latest), version)
	assert.False(t, dirty)
}

func TestRunMigrationsRejectsDatabaseNewerThanEmbedded(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "newer-schema.db")
	db, err := NewService(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	sqlDB, err := db.db.DB()
	require.NoError(t, err)
	_, err = sqlDB.Exec("UPDATE schema_migrations SET version = ?, dirty = ?", 43, false)
	require.NoError(t, err)

	err = runMigrations(sqlDB)
	require.Error(t, err)
	assert.ErrorContains(t, err, "newer than the latest embedded migration 42")

	var (
		version int
		dirty   bool
	)
	require.NoError(t, sqlDB.QueryRow("SELECT version, dirty FROM schema_migrations").Scan(&version, &dirty))
	assert.Equal(t, 43, version, "более новая схема не переписывается")
	assert.False(t, dirty)
}

func TestRunMigrationsCollapsesLegacyBroadcastMigration37(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "legacy-037.db")
	db, err := NewService(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	sqlDB, err := db.db.DB()
	require.NoError(t, err)
	_, err = sqlDB.Exec("UPDATE schema_migrations SET version = ?, dirty = ?", 37, false)
	require.NoError(t, err)
	require.NoError(t, runMigrations(sqlDB))
	version, dirty, err := migrationState(sqlDB)
	require.NoError(t, err)
	assert.Equal(t, uint(42), version)
	assert.False(t, dirty)
}

func TestRunMigrationsRefusesToRepairIncompleteNoTxMigration(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "partial-schema.db")
	db, err := NewService(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	sqlDB, err := db.db.DB()
	require.NoError(t, err)
	_, err = sqlDB.Exec(`CREATE TABLE subscription_nodes_old AS
		SELECT subscription_id, node_id, status, retry_count, retry_at, last_error, updated_at
		FROM subscription_nodes`)
	require.NoError(t, err)
	_, err = sqlDB.Exec("UPDATE schema_migrations SET version = ?, dirty = ?", 27, true)
	require.NoError(t, err)

	err = runMigrations(sqlDB)
	require.Error(t, err)
	assert.ErrorContains(t, err, "schema is incomplete")

	var (
		version int
		dirty   bool
	)
	require.NoError(t, sqlDB.QueryRow("SELECT version, dirty FROM schema_migrations").Scan(&version, &dirty))
	assert.Equal(t, 27, version)
	assert.True(t, dirty)
}

func TestForeignKeysMigrationSchemaComplete_PropagatesStatusQueryError(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "invalid-status-schema.db")
	db, err := NewService(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	sqlDB, err := db.db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	_, err = sqlDB.Exec("PRAGMA foreign_keys = OFF")
	require.NoError(t, err)
	_, err = sqlDB.Exec("DROP TABLE subscriptions")
	require.NoError(t, err)
	_, err = sqlDB.Exec(`CREATE TABLE subscriptions (
		"status VARCHAR(50) NOT NULL DEFAULT 'active' CHECK" TEXT
	)`)
	require.NoError(t, err)

	complete, err := foreignKeysMigrationSchemaComplete(sqlDB, 33)
	require.Error(t, err)
	assert.False(t, complete)
}

func TestRunMigrationsRepairsMetadataOnlyAfterCompleteNoTxMigration(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "complete-schema.db")
	db, err := NewService(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	sqlDB, err := db.db.DB()
	require.NoError(t, err)
	require.NoError(t, migrateTo(sqlDB, 27, true))
	_, err = sqlDB.Exec("UPDATE schema_migrations SET version = ?, dirty = ?", 27, true)
	require.NoError(t, err)

	require.NoError(t, runMigrations(sqlDB))

	var (
		version int
		dirty   bool
	)
	require.NoError(t, sqlDB.QueryRow("SELECT version, dirty FROM schema_migrations").Scan(&version, &dirty))
	assert.Equal(t, 42, version)
	assert.False(t, dirty)
}

func TestMigration_036StoresBroadcastStateOnExistingTable(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "broadcast-state.db")
	db, err := NewService(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	sqlDB, err := db.db.DB()
	require.NoError(t, err)

	rows, err := sqlDB.Query("PRAGMA table_info(broadcasts)")
	require.NoError(t, err)
	defer rows.Close()

	foundState := false
	foundColumns := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, typeName string
		var defaultValue any
		require.NoError(t, rows.Scan(&cid, &name, &typeName, &notNull, &defaultValue, &pk))
		foundColumns[name] = true
		if name == "recipients_state" {
			foundState = true
			assert.Equal(t, 1, notNull)
			assert.Contains(t, fmt.Sprint(defaultValue), "snapshot")
		}
	}
	require.NoError(t, rows.Err())
	assert.True(t, foundState)
	for _, name := range []string{"unreachable_count", "last_error", "retry_at", "retry_count"} {
		assert.True(t, foundColumns[name], "broadcasts must contain %s", name)
	}

	var tableCount int
	require.NoError(t, sqlDB.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'broadcast_recipients'").Scan(&tableCount))
	assert.Zero(t, tableCount)
}

func TestEnsureBroadcastColumns(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "legacy-broadcasts.db")
	db, err := NewService(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	sqlDB, err := db.db.DB()
	require.NoError(t, err)
	_, err = sqlDB.Exec("ALTER TABLE broadcasts DROP COLUMN recipients_state")
	require.NoError(t, err)
	require.NoError(t, ensureBroadcastColumns(sqlDB))
	for _, name := range []string{"recipients_state", "unreachable_count", "last_error", "retry_at", "retry_count"} {
		var count int
		require.NoError(t, sqlDB.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('broadcasts') WHERE name = ?`, name).Scan(&count))
		assert.Equal(t, 1, count, "legacy schema must gain %s", name)
	}
	var count int
	require.NoError(t, sqlDB.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('broadcasts') WHERE name = 'recipients_state'`).Scan(&count))
	assert.Equal(t, 1, count)
}

func TestMigrationVersionToInt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		version uint
		want    int
		wantErr bool
	}{
		{name: "positive", version: 31, want: 31},
		{name: "zero", version: 0, wantErr: true},
		{name: "overflow", version: ^uint(0)>>1 + 1, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := migrationVersionToInt(tt.version)
			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestMigration_Idempotency(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "test.db")

	db1, err := NewService(dbPath)
	require.NoError(t, err)

	ctx := context.Background()

	sub := &Subscription{
		TelegramID:     123456,
		Username:       "testuser",
		ClientID:       "client-123",
		SubscriptionID: "sub-123",
		Status:         "active",
	}
	err = db1.CreateSubscription(ctx, prepareForCreate(t, db1, sub), "")
	require.NoError(t, err)

	require.NoError(t, db1.Close())

	db2, err := NewService(dbPath)
	require.NoError(t, err)

	retrieved, err := db2.GetByTelegramID(ctx, 123456)
	require.NoError(t, err)
	assert.Equal(t, "testuser", retrieved.Username)
	assert.Equal(t, "active", retrieved.Status)

	require.NoError(t, db2.Close())
}

func TestMigration_RunMultipleTimes(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "test.db")

	// Initial open runs the full migration chain.
	db, err := NewService(dbPath)
	require.NoError(t, err, "Migration should succeed on first attempt")
	require.NoError(t, db.Close())

	// One re-open proves migrations are idempotent on subsequent starts.
	db, err = NewService(dbPath)
	require.NoError(t, err, "Migration should succeed on re-open")
	require.NoError(t, db.Close())
}

func TestMigration_InvalidSchema(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	f, err := os.Create(dbPath)
	require.NoError(t, err)

	_, err = f.WriteString("invalid sqlite content")
	if err != nil {
		t.Logf("Warning: failed to write to file: %v", err)
	}

	require.NoError(t, f.Close())

	_, err = NewService(dbPath)
	assert.Error(t, err)
}

func TestMigration_ProductsHaveRequiredName(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "test.db")

	db, err := NewService(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	sqlDB, err := db.db.DB()
	require.NoError(t, err)

	rows, err := sqlDB.Query("PRAGMA table_info(products)")
	require.NoError(t, err)

	defer rows.Close()

	type columnInfo struct {
		name     string
		typeName string
		notNull  int
	}

	var nameColumn *columnInfo

	for rows.Next() {
		var (
			cid            int
			name, typeName string
			notNull        int
			defaultValue   any
			pk             int
		)

		require.NoError(t, rows.Scan(&cid, &name, &typeName, &notNull, &defaultValue, &pk))

		if name == "name" {
			nameColumn = &columnInfo{name: name, typeName: typeName, notNull: notNull}
		}
	}

	require.NoError(t, rows.Err())
	require.NotNil(t, nameColumn)
	assert.Equal(t, "VARCHAR(255)", nameColumn.typeName)
	assert.Equal(t, 1, nameColumn.notNull)
}

// TestMigration_032_NormalizesInvalidRetryState verifies that legacy rows which
// violate the new invariant are normalized while the table is rebuilt.
func TestMigration_032_NormalizesInvalidRetryState(t *testing.T) {
	t.Parallel()

	// This test runs on a connection WITHOUT _foreign_keys=on: the legacy world
	// migration 032 was written for had FK enforcement disabled, and the retry
	// normalization is what this test verifies (the orphan binding surviving the
	// 033 table rebuild only exists in that FK-off world). With FK enabled, the
	// 033 rebuild would cascade-delete the binding instead, so the harness keeps
	// the raw (FK-off) connection.
	dbPath := filepath.Join(t.TempDir(), "test.db")
	sqlDB, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })

	source, err := iofs.New(migrationFiles, "migrations")
	require.NoError(t, err)
	driver, err := sqlite.WithInstance(sqlDB, &sqlite.Config{})
	require.NoError(t, err)
	m, err := migrate.NewWithInstance("iofs", source, "sqlite", driver)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })

	require.NoError(t, m.Up())

	// Return to the pre-032 schema, where legacy invalid retry state is still
	// representable, then insert the row that caused the production risk.
	require.NoError(t, m.Migrate(31))

	_, err = sqlDB.Exec(`INSERT INTO subscription_nodes
		(subscription_id, node_id, status, retry_count, retry_at, updated_at)
		VALUES (1, 1, 'active', 3, NULL, datetime('now'))`)
	require.NoError(t, err)

	require.NoError(t, m.Migrate(33))

	var (
		retryCount int
		retryAt    sql.NullString
	)
	require.NoError(t, sqlDB.QueryRow(`SELECT retry_count, retry_at
		FROM subscription_nodes WHERE subscription_id = 1 AND node_id = 1`).Scan(&retryCount, &retryAt))
	assert.Zero(t, retryCount)
	assert.False(t, retryAt.Valid)
}

// TestMigration_032_EnforcesRetryInvariant verifies that the retry invariant
// CHECK (retry_count = 0 OR retry_at IS NOT NULL) from migration 032 is actually
// enforced — migration 025's ALTER TABLE ADD CHECK was silently ignored by the
// sqlite driver, so this is the first migration that truly applies it.
func TestMigration_032_EnforcesRetryInvariant(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := NewService(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	sqlDB, err := db.db.DB()
	require.NoError(t, err)

	// FK enforcement is enabled on the pool (DSN _foreign_keys=on), so the
	// subscription_nodes rows below need real parent rows.
	_, err = sqlDB.Exec(`INSERT INTO subscriptions (telegram_id, username, client_id, subscription_id, status)
		VALUES (1, 'parent-sub', 'client-parent', 'sub-parent', 'active')`)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`INSERT INTO nodes (name, subscription_url) VALUES ('node-1', 'http://node-1')`)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`INSERT INTO nodes (name, subscription_url) VALUES ('node-2', 'http://node-2')`)
	require.NoError(t, err)

	// Violating insert: retry_count > 0 with NULL retry_at must be rejected.
	_, err = sqlDB.Exec(`INSERT INTO subscription_nodes
		(subscription_id, node_id, status, retry_count, retry_at, updated_at)
		VALUES (1, 1, 'active', 1, NULL, datetime('now'))`)
	require.Error(t, err, "insert with retry_count > 0 and NULL retry_at must fail")
	assert.ErrorContains(t, err, "CHECK")

	// Compliant insert: retry_count > 0 with retry_at set must succeed.
	_, err = sqlDB.Exec(`INSERT INTO subscription_nodes
		(subscription_id, node_id, status, retry_count, retry_at, updated_at)
		VALUES (1, 1, 'active', 1, datetime('now'), datetime('now'))`)
	require.NoError(t, err)

	// Compliant insert: retry_count = 0 with NULL retry_at must succeed.
	_, err = sqlDB.Exec(`INSERT INTO subscription_nodes
		(subscription_id, node_id, status, retry_count, retry_at, updated_at)
		VALUES (1, 2, 'active', 0, NULL, datetime('now'))`)
	require.NoError(t, err)
}

// TestMigration_005_CleansUpDuplicateInvites (and the dedup logic) now primarily
// validates the deduplication SQL that was moved into migration 004 for safety.
// The test still exercises the exact window-function dedup + unique index creation
// that protects legacy databases with pre-existing duplicates.
func TestMigration_005_CleansUpDuplicateInvites(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "test.db")

	// 1. Create DB (this runs all migrations including 005 + creates the unique index)
	db, err := NewService(dbPath)
	require.NoError(t, err)

	defer db.Close()

	sqlDB, err := db.db.DB()
	require.NoError(t, err)

	referrer := int64(999888777)

	// 2. Drop the unique index temporarily so we can simulate pre-005 duplicate data
	_, _ = sqlDB.Exec(`DROP INDEX IF EXISTS idx_invites_referrer_unique`)

	// 3. Insert three codes for the same referrer with different creation times
	//    (simulating what happened on legacy DBs for years)
	_, err = sqlDB.Exec(`
		INSERT INTO invites (code, referrer_tg_id, created_at) VALUES 
			('VERYOLD', ?, '2023-01-01 00:00:00'),
			('MIDDLE',  ?, '2024-05-01 00:00:00'),
			('NEWEST',  ?, '2025-03-01 00:00:00')
	`, referrer, referrer, referrer)
	require.NoError(t, err)

	// Verify we now have 3 rows (pre-005 state)
	var count int

	err = sqlDB.QueryRow("SELECT COUNT(*) FROM invites WHERE referrer_tg_id = ?", referrer).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 3, count, "Should have 3 duplicate invites before running 005 dedup logic")

	// 4. Execute the exact deduplication statement from 005 (window function version)
	_, err = sqlDB.Exec(`
		DELETE FROM invites
		WHERE rowid NOT IN (
			SELECT rowid
			FROM (
				SELECT rowid,
					   ROW_NUMBER() OVER (
						   PARTITION BY referrer_tg_id
						   ORDER BY created_at ASC, code ASC
					   ) AS rn
				FROM invites
			) ranked
			WHERE rn = 1
		)
	`)
	require.NoError(t, err)

	// 5. Re-create the unique index (second part of 005)
	_, err = sqlDB.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_invites_referrer_unique ON invites(referrer_tg_id)`)
	require.NoError(t, err)

	// 6. Assertions: only the oldest code remains
	err = sqlDB.QueryRow("SELECT COUNT(*) FROM invites WHERE referrer_tg_id = ?", referrer).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "005 dedup must leave exactly one code per referrer")

	var remainingCode string

	err = sqlDB.QueryRow("SELECT code FROM invites WHERE referrer_tg_id = ?", referrer).Scan(&remainingCode)
	require.NoError(t, err)
	assert.Equal(t, "VERYOLD", remainingCode, "005 must keep the oldest code by created_at")

	// 7. Bonus: after the index is back, inserting another code for the same referrer must fail
	_, err = sqlDB.Exec(`INSERT INTO invites (code, referrer_tg_id, created_at) VALUES ('SHOULDFAIL', ?, datetime('now'))`, referrer)
	assert.Error(t, err, "Unique index created by 005 must prevent future duplicates")
}

// TestMigration_033_EnforcesSubscriptionStatusCheck verifies that migration 033
// actually applies a CHECK constraint on subscriptions.status — only the statuses
// declared in models.go (active | expired | paused | canceled | revoked) are
// allowed, matching the behavior of subscription_nodes/orders.
func TestMigration_033_EnforcesSubscriptionStatusCheck(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := NewService(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	sqlDB, err := db.db.DB()
	require.NoError(t, err)

	// Violating insert: an arbitrary status string must be rejected.
	_, err = sqlDB.Exec(`INSERT INTO subscriptions (telegram_id, username, client_id, subscription_id, status)
		VALUES (888001, 'bogus-user', 'client-bogus', 'sub-bogus', 'bogus')`)
	require.Error(t, err, "insert with an unknown status must fail")
	assert.ErrorContains(t, err, "CHECK")

	// Compliant insert: 'revoked' is a declared status and must succeed.
	_, err = sqlDB.Exec(`INSERT INTO subscriptions (telegram_id, username, client_id, subscription_id, status)
		VALUES (888002, 'revoked-user', 'client-revoked', 'sub-revoked', 'revoked')`)
	require.NoError(t, err)

	// Compliant insert: the 'active' default must succeed.
	_, err = sqlDB.Exec(`INSERT INTO subscriptions (telegram_id, username, client_id, subscription_id)
		VALUES (888003, 'default-user', 'client-default', 'sub-default')`)
	require.NoError(t, err)
}

// TestMigration_033_NormalizesInvalidStatuses verifies that legacy rows with a
// NULL or unknown status are normalized to 'revoked' while the table is rebuilt.
// 'revoked' is the terminal status: the subserver serves 404 and the row stays
// in the database, which matches the "never delete subscriptions" policy.
func TestMigration_033_NormalizesInvalidStatuses(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := NewService(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	sqlDB, err := db.db.DB()
	require.NoError(t, err)

	source, err := iofs.New(migrationFiles, "migrations")
	require.NoError(t, err)
	driver, err := sqlite.WithInstance(sqlDB, &sqlite.Config{})
	require.NoError(t, err)
	m, err := migrate.NewWithInstance("iofs", source, "sqlite", driver)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })

	// Return to the pre-033 schema, where arbitrary statuses are still
	// representable, then insert the legacy rows.
	require.NoError(t, m.Migrate(32))

	_, err = sqlDB.Exec(`INSERT INTO subscriptions (telegram_id, username, client_id, subscription_id, status)
		VALUES (777001, 'legacy-garbage', 'client-garbage', 'sub-garbage', 'garbage')`)
	require.NoError(t, err)

	_, err = sqlDB.Exec(`INSERT INTO subscriptions (telegram_id, username, client_id, subscription_id, status)
		VALUES (777002, 'legacy-null', 'client-null', 'sub-null', NULL)`)
	require.NoError(t, err)

	require.NoError(t, m.Migrate(33))

	var garbageStatus string

	require.NoError(t, sqlDB.QueryRow(`SELECT status FROM subscriptions WHERE telegram_id = 777001`).Scan(&garbageStatus))
	assert.Equal(t, "revoked", garbageStatus)

	var nullStatus string

	require.NoError(t, sqlDB.QueryRow(`SELECT status FROM subscriptions WHERE telegram_id = 777002`).Scan(&nullStatus))
	assert.Equal(t, "revoked", nullStatus)
}

func TestMigration_042_BackfillsAndUniquesBroadcastIdempotencyKeys(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "broadcast-idempotency.db")
	sqlDB, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)

	source, err := iofs.New(migrationFiles, "migrations")
	require.NoError(t, err)
	driver, err := sqlite.WithInstance(sqlDB, &sqlite.Config{})
	require.NoError(t, err)
	m, err := migrate.NewWithInstance("iofs", source, "sqlite", driver)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })

	require.NoError(t, m.Migrate(41))
	for i := range 2 {
		_, err = sqlDB.Exec(`INSERT INTO broadcasts (name, message_text, created_at, updated_at)
			VALUES (?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, fmt.Sprintf("legacy-%d", i), "text")
		require.NoError(t, err)
	}

	require.NoError(t, m.Migrate(42))

	rows, err := sqlDB.Query(`SELECT id, idempotency_key FROM broadcasts ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()

	keys := make([]string, 0, 2)
	for rows.Next() {
		var id uint
		var key string
		require.NoError(t, rows.Scan(&id, &key))
		assert.Equal(t, fmt.Sprintf("legacy:%d", id), key)
		keys = append(keys, key)
	}
	require.NoError(t, rows.Err())
	assert.Len(t, keys, 2)

	_, err = sqlDB.Exec(`INSERT INTO broadcasts
		(name, message_text, idempotency_key, created_at, updated_at)
		VALUES ('duplicate', 'text', ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, keys[0])
	require.Error(t, err, "idempotency key must be unique")

	// Down-миграция 042: schema 42 → 41 (drop index + drop column). Релизный
	// runbook опирается на этот откат — версия и схема должны совпасть.
	require.NoError(t, m.Migrate(41))

	var rolledBackVersion uint
	var rolledBackDirty bool
	require.NoError(t, sqlDB.QueryRow(`SELECT version, dirty FROM schema_migrations`).Scan(&rolledBackVersion, &rolledBackDirty))
	assert.Equal(t, uint(41), rolledBackVersion)
	assert.False(t, rolledBackDirty)

	rows, err = sqlDB.Query(`PRAGMA table_info(broadcasts)`)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var (
			cid        int
			name       string
			columnType string
			notNull    int
			defaultVal any
			primaryKey int
		)
		require.NoError(t, rows.Scan(&cid, &name, &columnType, &notNull, &defaultVal, &primaryKey))
		assert.NotEqual(t, "idempotency_key", name)
	}
	require.NoError(t, rows.Err())
}
