package main

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Orijinaldeki materialized view yerine doğrudan tablodan okunur: senkron tek
// transaction olduğu için okuyanlar commit'e kadar eski veriyi görür (MVCC).
const schema = `
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TABLE IF NOT EXISTS gib_users (
	doc_type            text NOT NULL,
	identifier          text NOT NULL,
	title               text NOT NULL,
	title_lower         text NOT NULL,
	account_type        text,
	type                text,
	first_creation_time timestamp NOT NULL,
	aliases             jsonb NOT NULL,
	content_hash        text NOT NULL,
	PRIMARY KEY (doc_type, identifier)
);
CREATE INDEX IF NOT EXISTS gib_users_title_trgm ON gib_users USING gin (title_lower gin_trgm_ops);
CREATE INDEX IF NOT EXISTS gib_users_identifier_trgm ON gib_users USING gin (identifier gin_trgm_ops);

CREATE TABLE IF NOT EXISTS gib_changelog (
	id                  bigserial PRIMARY KEY,
	doc_type            text NOT NULL,
	identifier          text NOT NULL,
	change_type         text NOT NULL,
	changed_at          timestamp NOT NULL,
	title               text,
	account_type        text,
	type                text,
	first_creation_time timestamp,
	aliases             jsonb
);
CREATE INDEX IF NOT EXISTS gib_changelog_doc_time ON gib_changelog (doc_type, changed_at);

CREATE TABLE IF NOT EXISTS sync_meta (
	id              int PRIMARY KEY DEFAULT 1 CHECK (id = 1),
	last_sync_at    timestamp,
	last_attempt_at timestamp,
	last_failure_at timestamp,
	status          text NOT NULL DEFAULT 'never',
	error           text,
	duration_ms     bigint NOT NULL DEFAULT 0,
	pk_records      int NOT NULL DEFAULT 0,
	gb_records      int NOT NULL DEFAULT 0
);
INSERT INTO sync_meta (id) VALUES (1) ON CONFLICT DO NOTHING;

CREATE TABLE IF NOT EXISTS archive_files (
	file_name  text PRIMARY KEY,
	doc_type   text NOT NULL,
	size_bytes bigint NOT NULL,
	user_count int NOT NULL,
	created_at timestamp NOT NULL
);
`

func openDB(ctx context.Context, url string) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if _, err := pool.Exec(ctx, schema); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}
