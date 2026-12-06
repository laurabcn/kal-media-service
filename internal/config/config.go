// Package config reads the service configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
)

type S3 struct {
	Endpoint       string // used by the service itself (inside Docker: http://minio:9000)
	PublicEndpoint string // used in presigned URLs, must be reachable by the uploader
	Region         string
	Bucket         string
	AccessKey      string
	SecretKey      string
	PathStyle      bool // true for MinIO, false for DigitalOcean Spaces / AWS
}

type Config struct {
	HTTPAddr      string
	DatabaseURL   string
	APIKey        string
	S3            S3
	WebhookURL    string // optional: where the worker reports finished media
	WebhookSecret string
	MaxAttempts   int
	// KeepOriginals keeps uploaded files after processing; by default they are deleted.
	KeepOriginals bool
}

func Load() (Config, error) {
	c := Config{
		HTTPAddr:    env("HTTP_ADDR", ":8080"),
		DatabaseURL: os.Getenv("DATABASE_URL"),
		APIKey:      os.Getenv("API_KEY"),
		S3: S3{
			Endpoint:       os.Getenv("S3_ENDPOINT"),
			PublicEndpoint: os.Getenv("S3_PUBLIC_ENDPOINT"),
			Region:         env("S3_REGION", "us-east-1"),
			Bucket:         os.Getenv("S3_BUCKET"),
			AccessKey:      os.Getenv("S3_ACCESS_KEY"),
			SecretKey:      os.Getenv("S3_SECRET_KEY"),
			PathStyle:      env("S3_PATH_STYLE", "false") == "true",
		},
		KeepOriginals: env("KEEP_ORIGINALS", "false") == "true",
		WebhookURL:    os.Getenv("WEBHOOK_URL"),
		WebhookSecret: os.Getenv("WEBHOOK_SECRET"),
	}
	if c.S3.PublicEndpoint == "" {
		c.S3.PublicEndpoint = c.S3.Endpoint
	}

	var err error
	if c.MaxAttempts, err = strconv.Atoi(env("MAX_ATTEMPTS", "5")); err != nil {
		return Config{}, fmt.Errorf("MAX_ATTEMPTS: %w", err)
	}

	var errs []error
	for name, v := range map[string]string{
		"DATABASE_URL":  c.DatabaseURL,
		"API_KEY":       c.APIKey,
		"S3_ENDPOINT":   c.S3.Endpoint,
		"S3_BUCKET":     c.S3.Bucket,
		"S3_ACCESS_KEY": c.S3.AccessKey,
		"S3_SECRET_KEY": c.S3.SecretKey,
	} {
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is required", name))
		}
	}
	if c.WebhookURL != "" && c.WebhookSecret == "" {
		errs = append(errs, errors.New("WEBHOOK_SECRET is required when WEBHOOK_URL is set"))
	}
	if err := errors.Join(errs...); err != nil {
		return Config{}, err
	}
	return c, nil
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
