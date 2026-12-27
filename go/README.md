# giblist (Go)

GİB e-Fatura / e-İrsaliye mükellef listesi servisi; `src/` altındaki .NET servisinin Go uyarlaması.

```sh
./run.sh        # veritabanını oluşturur, derler, http://127.0.0.1:8080 adresinde başlatır
./run.sh sync   # yalnız tek seferlik senkronizasyon (Worker)
go test ./...
```

Gerekenler: Go 1.24+, yerelde çalışan PostgreSQL (`pg_trgm`).

## Veri kaynağı

Varsayılan adres GİB **test** ortamıdır (`merkeztest.gib.gov.tr`). Canlı liste için
`GIB_PK_URL` ve `GIB_GB_URL` verilmelidir.

## Ayarlar (ortam değişkeni)

| Değişken | Varsayılan |
|---|---|
| `ADDR` | `127.0.0.1:8080` |
| `DATABASE_URL` | `postgres://localhost:5432/giblist_go?sslmode=disable` |
| `GIB_PK_URL`, `GIB_GB_URL` | GİB test ortamı |
| `DATA_DIR` | `data` |
| `SYNC_INTERVAL_HOURS` | 6 |
| `CHANGE_RETENTION_DAYS` / `ARCHIVE_RETENTION_DAYS` | 30 / 7 |
| `MAX_REMOVAL_PERCENT` | 10 |
| `MAX_SYNC_STALENESS_HOURS` | 24 |
| `AUTH_ENABLED`, `AUTH_CLIENTS` (`key:secret:ad,...`) | kapalı |
| `SLACK_WEBHOOK_URL`, `HTTP_WEBHOOK_URL`, `HTTP_WEBHOOK_SECRET` | kapalı |

`AUTH_ENABLED=true` iken tarayıcı arayüzü imza üretmediği için API çağrıları 401 alır.

## .NET sürümünden farklar

- Materialized view yok: senkron tek transaction olduğundan okuyanlar commit'e kadar eski veriyi görür.
- İki belge türü tek tabloda (`doc_type`).
- Ek uçlar: `/api/v1/search` (birleşik arama), `POST /api/v1/sync`.
- Taşınmayanlar: Redis, S3, Grafana/Prometheus yığını, k8s, .NET istemci kütüphanesi.
- Webhook'larda `HealthStatusChanged` olayı yok, Slack mesajı düz metin; metrikler sayaç düzeyinde.
