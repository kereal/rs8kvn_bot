package database

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/kereal/rs8kvn_bot/internal/config"
	"github.com/kereal/rs8kvn_bot/internal/logger"

	gormsqlite "gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// Service provides database operations with proper dependency injection.
type Service struct {
	db *gorm.DB
	// path — файл SQLite до перевода в DSN (для размера и пути в админке).
	path string

	// pendingMu защищает создание pending-платежа для провайдеров, которых не
	// покрывает частичный уникальный индекс 034 (только payment_provider='platega').
	// Один процесс, один SQLite-файл — мьютекса достаточно.
	pendingMu sync.Mutex
}

// FilePath returns the SQLite file the service was opened on, as the caller
// passed it. It is empty for handles created outside NewService.
func (s *Service) FilePath() string {
	return s.path
}

// GetDB returns the underlying *gorm.DB instance.
// ⚠️ Test use only: production code should use domain methods (subscriptions, nodes, etc.)
// or Transaction(ctx, fn) instead of bypassing the service layer.
func (s *Service) GetDB() *gorm.DB {
	return s.db
}

func (s *Service) Transaction(ctx context.Context, fn func(*gorm.DB) error) error {
	return s.db.WithContext(ctx).Transaction(fn)
}

// NewService creates a new database service.
func NewService(dbPath string) (*Service, error) {
	dbDir := filepath.Dir(dbPath)

	err := os.MkdirAll(dbDir, 0750)
	if err != nil {
		return nil, fmt.Errorf("failed to create database directory: %w", err)
	}

	// SQLite serializes writers; keep transient contention from surfacing as
	// random "database is locked" webhook failures during concurrent payment
	// and expiry transitions. The busy timeout is part of the DSN so it applies
	// to every pooled connection, not only the one used for this setup query.
	originalPath := dbPath
	dbPath = sqliteBusyTimeoutDSN(dbPath)

	db, err := gorm.Open(gormsqlite.Open(dbPath), &gorm.Config{
		PrepareStmt: false,
		Logger:      gormlogger.New(log.New(io.Discard, "", 0), gormlogger.Config{SlowThreshold: 200 * time.Millisecond, LogLevel: gormlogger.Silent}),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	// Get underlying SQL DB for migrations
	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("failed to get underlying SQL DB: %w", err)
	}

	// Run database migrations using golang-migrate
	err = runMigrations(sqlDB)
	if err != nil {
		return nil, fmt.Errorf("failed to run migrations: %w", err)
	}

	sqlDB.SetMaxOpenConns(config.MaxOpenConns)
	sqlDB.SetMaxIdleConns(config.MaxIdleConnsDB)
	sqlDB.SetConnMaxLifetime(config.ConnMaxLifetime)
	sqlDB.SetConnMaxIdleTime(config.ConnMaxIdleTime)

	err = sqlDB.Ping()
	if err != nil {
		return nil, fmt.Errorf("database connection test failed: %w", err)
	}

	// Seed default plans if none exist
	var count int64

	err = db.WithContext(context.Background()).Model(&Plan{}).Count(&count).Error
	if err != nil {
		return nil, fmt.Errorf("failed to count default plans: %w", err)
	}

	if count == 0 {
		err = db.WithContext(context.Background()).Transaction(func(tx *gorm.DB) error {
			planErr := tx.Create(&Plan{
				Name:         TrialPlanName,
				DevicesLimit: 1,
				TrafficLimit: TrialPlanTrafficBytes,
			}).Error
			if planErr != nil {
				return fmt.Errorf("failed to seed default trial plan: %w", planErr)
			}

			planErr = tx.Create(&Plan{
				Name:         FreePlanName,
				DevicesLimit: 1,
				TrafficLimit: FreePlanTrafficBytes,
			}).Error
			if planErr != nil {
				return fmt.Errorf("failed to seed default free plan: %w", planErr)
			}

			return nil
		})
		if err != nil {
			return nil, err
		}

		logger.Info("Inserted default trial/free plans")
	}

	warmGORMSchema(db)

	return &Service{db: db, path: originalPath}, nil
}

// warmGORMSchema pre-parses the GORM schema for every model and admin view
// type once, sequentially, before the handle is handed to concurrent consumers.
// GORM caches a Schema pointer before parseRelation has finished, so two
// goroutines that trigger the same type's first parse concurrently race on its
// Relations map (BuildQuerySQL reads it while parseRelation writes it — a data
// race surfaced under -race when parallel requests first-touch a type).
// Warming the schema cache at construction removes that lazy-parse window.
// DryRun runs the query callbacks (which parse the schema) without executing
// against the database.
func warmGORMSchema(db *gorm.DB) {
	models := []any{
		&Plan{}, &Product{}, &PlanNode{}, &Subscription{}, &SubscriptionNode{},
		&Node{}, &Order{}, &Invite{}, &Broadcast{}, &BroadcastRecipient{},
		&TrialRequest{}, &AuditLog{},
		&BroadcastOverview{}, &InviteOverview{}, &NodeOverview{}, &OrderOverview{},
		&PlanOverview{}, &ProductOverview{}, &RevenueDay{}, &RevenueStats{},
		&RevenueTotals{}, &SubscriptionNodeView{}, &SubscriptionOverview{}, &SyncQueueRow{},
	}

	for _, model := range models {
		dst := reflect.New(reflect.TypeOf(model).Elem()).Interface()
		// Best-effort: a DryRun schema parse cannot fail for a valid struct, but
		// an unexpected table/field combination must not block startup.
		_ = db.Session(&gorm.Session{DryRun: true}).Model(model).Find(dst).Error
	}
}

func sqliteBusyTimeoutDSN(path string) string {
	// _journal_mode=WAL lets SQLite serve concurrent readers alongside a single
	// writer (no table-level share lock), which pairs with the small pool above.
	// _foreign_keys=on is a per-connection DSN parameter: mattn/go-sqlite3 keeps
	// FK enforcement OFF by default, so every pooled connection would ignore the
	// PRAGMA foreign_keys statements the migrations rely on. Enabling it here
	// makes FK enforcement consistent for all connections (and the connection
	// that ran the last PRAGMA foreign_keys = ON migration).
	if strings.Contains(path, "?") {
		return path + "&_journal_mode=WAL&_busy_timeout=5000&_foreign_keys=on"
	}

	return path + "?_journal_mode=WAL&_busy_timeout=5000&_foreign_keys=on"
}

// Close closes the database connection.
func (s *Service) Close() error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}

	return sqlDB.Close()
}

// Ping checks the database connection health.
func (s *Service) Ping(ctx context.Context) error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}

	return sqlDB.PingContext(ctx)
}

// GetPoolStats returns current database connection pool statistics.
func (s *Service) GetPoolStats() (*PoolStats, error) {
	sqlDB, err := s.db.DB()
	if err != nil {
		return nil, err
	}

	stats := sqlDB.Stats()

	return &PoolStats{
		MaxOpen:       stats.MaxOpenConnections,
		Open:          stats.OpenConnections,
		InUse:         stats.InUse,
		Idle:          stats.Idle,
		WaitCount:     stats.WaitCount,
		WaitDuration:  stats.WaitDuration,
		MaxIdleClosed: stats.MaxIdleClosed,
	}, nil
}
