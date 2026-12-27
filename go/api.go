package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

//go:embed web/index.html
var indexHTML []byte

var idPattern = regexp.MustCompile(`^\d{10,11}$`)

// badRequest istemci hatası.
type badRequest string

func (e badRequest) Error() string { return string(e) }

var errNotFound = errors.New("bulunamadı")

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("yanıt yazılamadı", "err", err)
	}
}

// api doğrulama, metrik, X-Last-Sync-At ve hata eşlemesini ortaklaştırır.
func (a *App) api(fn func(*http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.authorized(r) {
			writeJSON(w, 401, map[string]string{"error": "kimlik doğrulama başarısız"})
			return
		}
		a.metrics.queries.Add(1)
		a.setSyncHeader(w, r)
		v, err := fn(r)
		var bad badRequest
		switch {
		case err == nil:
			writeJSON(w, 200, v)
		case errors.As(err, &bad):
			writeJSON(w, 400, map[string]string{"error": bad.Error()})
		case errors.Is(err, errNotFound):
			writeJSON(w, 404, map[string]string{"error": err.Error()})
		case errors.Is(err, errExpired):
			writeJSON(w, 410, map[string]string{"error": "Belirtilen tarih changelog saklama süresi dışında; tam liste yeniden indirilmeli."})
		default:
			a.metrics.queryErrors.Add(1)
			slog.Error("istek hatası", "yol", r.URL.Path, "err", err)
			writeJSON(w, 500, map[string]string{"error": "sunucu hatası"})
		}
	}
}

func (a *App) setSyncHeader(w http.ResponseWriter, r *http.Request) {
	var last *time.Time
	if err := a.db.QueryRow(r.Context(), "SELECT last_sync_at FROM sync_meta").Scan(&last); err == nil && last != nil {
		w.Header().Set("X-Last-Sync-At", last.Format(timeLayouts[0]))
	}
}

func intParam(r *http.Request, name string, def, max int) (int, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > max {
		return 0, badRequest(name + " 1 ile " + strconv.Itoa(max) + " arasında olmalı")
	}
	return n, nil
}

func timeParam(r *http.Request, name string) (*time.Time, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return nil, nil
	}
	if len(s) == len("2006-01-02T15:04") {
		s += ":00"
	}
	t, ok := parseTime(s)
	if !ok {
		return nil, badRequest(name + " geçerli bir tarih olmalı (2006-01-02T15:04:05)")
	}
	return &t, nil
}

func searchParams(r *http.Request) (q string, page, size int, err error) {
	q = strings.TrimSpace(r.URL.Query().Get("search"))
	if q == "" || len([]rune(q)) > 200 {
		return "", 0, 0, badRequest("search 1-200 karakter olmalı")
	}
	if page, err = intParam(r, "page", 1, 1_000_000); err != nil {
		return
	}
	size, err = intParam(r, "pageSize", 20, 100)
	return
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()

	for _, doc := range docTypes {
		base := "/api/v1/" + doc

		mux.HandleFunc("GET "+base+"/{identifier}", a.api(func(r *http.Request) (any, error) {
			id := r.PathValue("identifier")
			if !idPattern.MatchString(id) {
				return nil, badRequest("VKN/TCKN 10 veya 11 haneli rakam olmalı")
			}
			before, err := timeParam(r, "firstCreationTime")
			if err != nil {
				return nil, err
			}
			u, err := a.lookup(r.Context(), doc, id, before)
			if err == nil && u == nil {
				err = errNotFound
			}
			return u, err
		}))

		mux.HandleFunc("GET "+base, a.api(func(r *http.Request) (any, error) {
			q, page, size, err := searchParams(r)
			if err != nil {
				return nil, err
			}
			return a.search(r.Context(), doc, q, page, size)
		}))

		mux.HandleFunc("POST "+base+"/batch", a.api(func(r *http.Request) (any, error) {
			var body struct {
				Identifiers []string `json:"identifiers"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<16)).Decode(&body); err != nil {
				return nil, badRequest("geçersiz JSON")
			}
			if len(body.Identifiers) == 0 || len(body.Identifiers) > 100 {
				return nil, badRequest("1-100 kimlik numarası gönderin")
			}
			ids, seen := []string{}, map[string]bool{}
			for _, id := range body.Identifiers {
				if !idPattern.MatchString(id) {
					return nil, badRequest("geçersiz kimlik numarası: " + truncate(id, 20))
				}
				if !seen[id] {
					seen[id], ids = true, append(ids, id)
				}
			}
			users, err := a.queryUsers(r.Context(), "SELECT "+userCols+" FROM gib_users WHERE doc_type=$1 AND identifier=ANY($2)", doc, ids)
			if err != nil {
				return nil, err
			}
			for _, u := range users {
				delete(seen, u.Identifier)
			}
			notFound := []string{}
			for _, id := range ids {
				if seen[id] {
					notFound = append(notFound, id)
				}
			}
			return map[string]any{"items": users, "notFound": notFound, "totalRequested": len(ids), "totalFound": len(users)}, nil
		}))

		mux.HandleFunc("GET "+base+"/changes", a.api(func(r *http.Request) (any, error) {
			since, err := timeParam(r, "since")
			if err != nil || since == nil {
				return nil, badRequest("since zorunlu (2006-01-02T15:04:05)")
			}
			until, err := timeParam(r, "until")
			if err != nil {
				return nil, err
			}
			page, err := intParam(r, "page", 1, 1_000_000)
			if err != nil {
				return nil, err
			}
			size, err := intParam(r, "pageSize", 100, 1000)
			if err != nil {
				return nil, err
			}
			return a.changes(r.Context(), doc, *since, until, page, size)
		}))

		mux.HandleFunc("GET "+base+"/archives", a.api(func(r *http.Request) (any, error) {
			rows, err := a.db.Query(r.Context(), `SELECT file_name AS "fileName", size_bytes AS "sizeBytes", user_count AS "userCount",
				to_char(created_at,'YYYY-MM-DD"T"HH24:MI:SS') AS "createdAt"
				FROM archive_files WHERE doc_type=$1 ORDER BY created_at DESC`, doc)
			if err != nil {
				return nil, err
			}
			list, err := pgx.CollectRows(rows, pgx.RowToMap)
			if list == nil {
				list = []map[string]any{}
			}
			return list, err
		}))

		mux.HandleFunc("GET "+base+"/archives/{fileName}", func(w http.ResponseWriter, r *http.Request) {
			if !a.authorized(r) {
				writeJSON(w, 401, map[string]string{"error": "kimlik doğrulama başarısız"})
				return
			}
			// Yalnız veritabanında kayıtlı adlar sunulur (path traversal yok).
			var name string
			err := a.db.QueryRow(r.Context(), `SELECT file_name FROM archive_files
				WHERE doc_type=$1 AND ($2='latest' OR file_name=$2) ORDER BY created_at DESC LIMIT 1`,
				doc, r.PathValue("fileName")).Scan(&name)
			if err != nil {
				http.Error(w, "arşiv bulunamadı", http.StatusNotFound)
				return
			}
			a.setSyncHeader(w, r)
			w.Header().Set("Content-Type", "application/gzip")
			w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
			http.ServeFile(w, r, filepath.Join(a.cfg.DataDir, "archives", name))
		})
	}

	mux.HandleFunc("GET /api/v1/search", a.api(func(r *http.Request) (any, error) {
		q, page, size, err := searchParams(r)
		if err != nil {
			return nil, err
		}
		return a.combined(r.Context(), q, page, size)
	}))

	mux.HandleFunc("GET /api/v1/status", a.api(func(r *http.Request) (any, error) {
		return a.status(r.Context())
	}))

	mux.HandleFunc("POST /api/v1/sync", a.api(func(r *http.Request) (any, error) {
		// Başka siteden tetiklenmesin: tarayıcılar Origin gönderir.
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
			return nil, badRequest("geçersiz origin")
		}
		if a.syncing.Load() {
			return nil, badRequest(errBusy.Error())
		}
		a.startSync()
		return map[string]string{"status": "started"}, nil
	}))

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		checks := map[string]string{"postgresql": "Healthy", "sync_freshness": "Healthy", "archive_storage": "Healthy"}
		s, err := a.status(r.Context())
		if err != nil {
			checks["postgresql"], checks["sync_freshness"] = "Unhealthy", "Unhealthy"
		} else {
			var fresh bool
			err = a.db.QueryRow(r.Context(), "SELECT coalesce("+nowTR+" - last_sync_at < make_interval(secs => $1), false) FROM sync_meta",
				a.cfg.MaxStaleness.Seconds()).Scan(&fresh)
			if err != nil || !fresh || s.Status == "failed" {
				checks["sync_freshness"] = "Degraded"
			}
		}
		if _, err := os.Stat(filepath.Join(a.cfg.DataDir, "archives")); err != nil {
			checks["archive_storage"] = "Degraded"
		}
		overall, code := "Healthy", 200
		for _, v := range checks {
			if v == "Unhealthy" {
				overall, code = v, 503
			} else if v == "Degraded" && overall == "Healthy" {
				overall = v
			}
		}
		writeJSON(w, code, map[string]any{"status": overall, "checks": checks})
	})

	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		s, err := a.status(r.Context())
		if err != nil {
			http.Error(w, "veritabanı hatası", 500)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		a.writeMetrics(w, s)
	})

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	})
	return mux
}
