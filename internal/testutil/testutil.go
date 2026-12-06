// Package testutil sets up the real Postgres and S3 that integration tests run
// against. It is imported by tests only.
//
// The services come from the environment (see `make test-integration` and the
// CI workflow). If they are missing the test is skipped, unless CI is set, in
// which case it fails: a green CI run must never mean "nothing was checked".
package testutil

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"kal/internal/config"
	"kal/internal/storage"
)

func env(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s is not set: integration tests must not be skipped in CI", name)
		}
		t.Skipf("%s is not set; run `make test-integration`", name)
	}
	return v
}

// NewID returns a random lowercase UUID (version 4), the format the service accepts.
func NewID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func randomSuffix() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// NewDB creates an empty database with the real schema applied, and drops it
// when the test ends. Every test gets its own, so tests cannot affect each other.
func NewDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	adminURL := env(t, "TEST_DATABASE_URL")
	ctx := context.Background()

	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect to postgres: %v", err)
	}
	defer func() { _ = admin.Close(ctx) }()

	name := "kal_test_" + randomSuffix()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create database: %v", err)
	}

	cfg, err := pgxpool.ParseConfig(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect to %s: %v", name, err)
	}

	t.Cleanup(func() {
		pool.Close()
		conn, err := pgx.Connect(ctx, adminURL)
		if err != nil {
			t.Errorf("reconnect to drop %s: %v", name, err)
			return
		}
		defer func() { _ = conn.Close(ctx) }()
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})

	for _, file := range migrations(t) {
		sql, err := os.ReadFile(file) //nolint:gosec // our own migration files
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply %s: %v", filepath.Base(file), err)
		}
	}
	return pool
}

// migrations returns db/migrations/*.sql in order, found from the repo root.
func migrations(t *testing.T) []string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found: cannot locate db/migrations")
		}
		dir = parent
	}
	files, err := filepath.Glob(filepath.Join(dir, "db", "migrations", "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no migrations found under %s: %v", dir, err)
	}
	sort.Strings(files)
	return files
}

// S3Config reads the object store settings from the environment.
func S3Config(t *testing.T) config.S3 {
	t.Helper()
	endpoint := env(t, "TEST_S3_ENDPOINT")
	public := os.Getenv("TEST_S3_PUBLIC_ENDPOINT")
	if public == "" {
		public = endpoint
	}
	return config.S3{
		Endpoint:       endpoint,
		PublicEndpoint: public,
		Region:         "us-east-1",
		Bucket:         env(t, "TEST_S3_BUCKET"),
		AccessKey:      env(t, "TEST_S3_ACCESS_KEY"),
		SecretKey:      env(t, "TEST_S3_SECRET_KEY"),
		PathStyle:      true,
	}
}

// NewStore returns the real S3 adapter, creating the bucket if it is missing.
// Objects are not cleaned up: tests use random IDs, and the store is disposable.
func NewStore(t *testing.T) *storage.S3 {
	t.Helper()
	cfg := S3Config(t)
	ctx := context.Background()

	awsCfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithRegion(cfg.Region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfg.AccessKey, cfg.SecretKey, "")),
	)
	if err != nil {
		t.Fatal(err)
	}
	raw := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(cfg.Endpoint)
		o.UsePathStyle = cfg.PathStyle
	})

	// The store may still be starting up in CI, so retry for a while.
	deadline := time.Now().Add(60 * time.Second)
	for {
		_, err = raw.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(cfg.Bucket)})
		var owned *types.BucketAlreadyOwnedByYou
		var exists *types.BucketAlreadyExists
		if err == nil || errors.As(err, &owned) || errors.As(err, &exists) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("create bucket %q: %v", cfg.Bucket, err)
		}
		time.Sleep(time.Second)
	}

	store, err := storage.NewS3(ctx, cfg)
	if err != nil {
		t.Fatal(fmt.Errorf("new store: %w", err))
	}
	return store
}
