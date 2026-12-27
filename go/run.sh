#!/bin/sh
# Yerel PostgreSQL üzerinde veritabanını hazırlayıp servisi başlatır.
set -e
cd "$(dirname "$0")"
psql -d postgres -Atc "select 1 from pg_database where datname='giblist_go'" | grep -q 1 || createdb giblist_go
go build -o bin/giblist .
exec ./bin/giblist "$@"
