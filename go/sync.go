package main

import (
	"archive/zip"
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	docInvoice  = "einvoice"
	docDespatch = "edespatch"
	lockID      = 8370142691
	nowTR       = "(now() AT TIME ZONE 'Europe/Istanbul')"
)

var docTypes = []string{docInvoice, docDespatch}

var xmlDocTypes = map[string]string{"Invoice": docInvoice, "DespatchAdvice": docDespatch}

var errBusy = errors.New("başka bir senkronizasyon çalışıyor")

type diffStats struct {
	Added          int `json:"added"`
	Modified       int `json:"modified"`
	Removed        int `json:"removed"`
	SkippedRemoval int `json:"skippedRemoval"`
}

// Sync listeleri indirir, farkı uygular, arşiv üretir ve sonucu bildirir.
func (a *App) Sync(ctx context.Context) (err error) {
	if !a.syncMu.TryLock() {
		return errBusy
	}
	defer a.syncMu.Unlock()
	a.syncing.Store(true)
	defer a.syncing.Store(false)

	start := time.Now()
	if _, err := a.db.Exec(ctx, "UPDATE sync_meta SET last_attempt_at="+nowTR); err != nil {
		return err
	}

	stats, err := a.load(ctx, start)
	if errors.Is(err, errBusy) {
		return err
	}
	if err != nil {
		a.metrics.syncFail.Add(1)
		bg := context.WithoutCancel(ctx)
		if _, e := a.db.Exec(bg, "UPDATE sync_meta SET status='failed', error=$1, last_failure_at="+nowTR, truncate(err.Error(), 2000)); e != nil {
			slog.Error("hata durumu yazılamadı", "err", e)
		}
		a.notify("SyncFailed", "GİB senkronizasyonu başarısız", map[string]any{"error": err.Error()})
		return err
	}
	a.clearCache()

	if err := a.writeArchives(ctx); err != nil {
		slog.Warn("arşiv üretilemedi", "err", err)
		if _, e := a.db.Exec(ctx, "UPDATE sync_meta SET status='partial', error=$1", truncate(err.Error(), 2000)); e != nil {
			return e
		}
		a.notify("SyncPartial", "Senkronizasyon uyarıyla tamamlandı", map[string]any{"error": err.Error()})
	} else {
		a.notify("SyncCompleted", "GİB senkronizasyonu tamamlandı", map[string]any{"stats": stats})
	}
	a.metrics.syncOK.Add(1)
	slog.Info("senkronizasyon bitti", "süre", time.Since(start).Round(time.Millisecond), "fark", stats)
	return nil
}

func (a *App) load(ctx context.Context, start time.Time) (map[string]diffStats, error) {
	tmp, err := os.MkdirTemp("", "giblist-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	lists := []struct{ kind, url, path string }{
		{"PK", a.cfg.PkURL, filepath.Join(tmp, "pk.zip")},
		{"GB", a.cfg.GbURL, filepath.Join(tmp, "gb.zip")},
	}
	for _, l := range lists {
		slog.Info("indiriliyor", "liste", l.kind, "url", l.url)
		if err := download(ctx, l.url, l.path); err != nil {
			return nil, fmt.Errorf("%s listesi indirilemedi: %w", l.kind, err)
		}
	}

	tx, err := a.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))

	var locked bool
	if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", lockID).Scan(&locked); err != nil {
		return nil, err
	}
	if !locked {
		return nil, errBusy
	}
	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE staging (
		doc_type text, list_type text, identifier text, title text, title_lower text,
		account_type text, type text, first_creation_time timestamp,
		alias text, alias_created timestamp) ON COMMIT DROP`); err != nil {
		return nil, err
	}

	counts := map[string]int{}
	for _, l := range lists {
		n, err := stageList(ctx, tx, l.kind, l.path)
		if err != nil {
			return nil, fmt.Errorf("%s listesi okunamadı: %w", l.kind, err)
		}
		counts[l.kind] = n
		slog.Info("okundu", "liste", l.kind, "kayıt", n)
	}
	if _, err := tx.Exec(ctx, "CREATE INDEX ON staging (doc_type, identifier); ANALYZE staging"); err != nil {
		return nil, err
	}

	stats := map[string]diffStats{}
	for _, doc := range docTypes {
		st, err := a.diff(ctx, tx, doc)
		if err != nil {
			return nil, fmt.Errorf("%s fark hesabı: %w", doc, err)
		}
		stats[doc] = st
	}

	if _, err := tx.Exec(ctx, "DELETE FROM gib_changelog WHERE changed_at < "+nowTR+" - make_interval(days => $1)", a.cfg.ChangeRetention); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE sync_meta SET status='success', error=NULL, last_failure_at=NULL,
		last_sync_at=`+nowTR+`, duration_ms=$1, pk_records=$2, gb_records=$3`,
		time.Since(start).Milliseconds(), counts["PK"], counts["GB"]); err != nil {
		return nil, err
	}
	return stats, tx.Commit(ctx)
}

func download(ctx context.Context, url, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, res.Body); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

const copyBatch = 25000

// stageList zip içindeki XML'i akışla okuyup COPY ile staging tablosuna yazar.
// Silinmiş (DeletionTime dolu) takma adlar alınmaz.
func stageList(ctx context.Context, tx pgx.Tx, kind, zipPath string) (int, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, err
	}
	defer zr.Close()

	cols := []string{"doc_type", "list_type", "identifier", "title", "title_lower", "account_type", "type", "first_creation_time", "alias", "alias_created"}
	rows := make([][]any, 0, copyBatch)
	flush := func() error {
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"staging"}, cols, pgx.CopyFromRows(rows))
		rows = rows[:0]
		return err
	}

	for _, f := range zr.File {
		if !strings.HasSuffix(strings.ToLower(f.Name), ".xml") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return 0, err
		}
		defer rc.Close()
		bad := 0
		n, err := parseUsers(rc, func(u xmlUser) error {
			first, ok := parseTime(u.FirstCreationTime)
			if !ok || u.Identifier == "" {
				bad++
				return nil
			}
			for _, d := range u.Documents {
				doc, ok := xmlDocTypes[d.Type]
				if !ok {
					continue
				}
				for _, al := range d.Aliases {
					if al.DeletionTime != "" {
						continue
					}
					created, _ := parseTime(al.CreationTime)
					for _, name := range al.Names {
						rows = append(rows, []any{doc, kind, u.Identifier, u.Title, lowerTR(u.Title), u.AccountType, u.Type, first, name, created})
					}
				}
			}
			if len(rows) >= copyBatch {
				return flush()
			}
			return nil
		})
		if err != nil {
			return n, err
		}
		if n > 0 && float64(bad)/float64(n) >= 0.05 {
			return n, fmt.Errorf("kayıtların %d/%d tanesi bozuk", bad, n)
		}
		return n, flush()
	}
	return 0, errors.New("zip içinde XML yok")
}

func (a *App) diff(ctx context.Context, tx pgx.Tx, doc string) (diffStats, error) {
	var st diffStats
	// doc sabit listeden gelir; CREATE TABLE AS parametre kabul etmez.
	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE new_data ON COMMIT DROP AS
		SELECT *, md5(concat_ws('|', identifier, title_lower, account_type, type, first_creation_time, signature)) AS content_hash
		FROM (
			SELECT identifier, max(title) title, max(title_lower) title_lower,
				max(account_type) account_type, max(type) type,
				max(first_creation_time) first_creation_time,
				jsonb_agg(jsonb_build_object('name', alias, 'type', list_type,
					'creationTime', to_char(alias_created, 'YYYY-MM-DD"T"HH24:MI:SS'))
					ORDER BY alias, list_type, alias_created) aliases,
				string_agg(alias || ':' || list_type, ',' ORDER BY alias, list_type) signature
			FROM staging WHERE doc_type = '`+doc+`' GROUP BY identifier
		) g`); err != nil {
		return st, err
	}

	var current int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM gib_users WHERE doc_type=$1", doc).Scan(&current); err != nil {
		return st, err
	}
	const missing = `FROM gib_users u WHERE u.doc_type=$1
		AND NOT EXISTS (SELECT 1 FROM new_data n WHERE n.identifier=u.identifier)`
	if err := tx.QueryRow(ctx, "SELECT count(*) "+missing, doc).Scan(&st.Removed); err != nil {
		return st, err
	}
	remove := true
	if current > 0 && float64(st.Removed)*100/float64(current) > a.cfg.MaxRemovalPct {
		slog.Warn("güvenli silme koruması: silme atlandı", "tür", doc, "silinecek", st.Removed, "toplam", current)
		a.notify("RemovalGuardTriggered", "Toplu silme engellendi", map[string]any{"documentType": doc, "removal": st.Removed, "total": current})
		st.SkippedRemoval, st.Removed, remove = st.Removed, 0, false
	}

	if err := tx.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE u.identifier IS NULL),
		count(*) FILTER (WHERE u.content_hash <> n.content_hash)
		FROM new_data n LEFT JOIN gib_users u ON u.doc_type=$1 AND u.identifier=n.identifier`, doc).Scan(&st.Added, &st.Modified); err != nil {
		return st, err
	}

	// İlk yüklemede changelog yazılmaz.
	if current > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO gib_changelog
			(doc_type, identifier, change_type, changed_at, title, account_type, type, first_creation_time, aliases)
			SELECT $1, n.identifier, CASE WHEN u.identifier IS NULL THEN 'added' ELSE 'modified' END, `+nowTR+`,
				n.title, n.account_type, n.type, n.first_creation_time, n.aliases
			FROM new_data n LEFT JOIN gib_users u ON u.doc_type=$1 AND u.identifier=n.identifier
			WHERE u.identifier IS NULL OR u.content_hash <> n.content_hash`, doc); err != nil {
			return st, err
		}
		if remove {
			if _, err := tx.Exec(ctx, `INSERT INTO gib_changelog (doc_type, identifier, change_type, changed_at)
				SELECT $1, u.identifier, 'removed', `+nowTR+" "+missing, doc); err != nil {
				return st, err
			}
		}
	}
	if remove {
		if _, err := tx.Exec(ctx, "DELETE "+missing, doc); err != nil {
			return st, err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gib_users AS u
		(doc_type, identifier, title, title_lower, account_type, type, first_creation_time, aliases, content_hash)
		SELECT $1, identifier, title, title_lower, account_type, type, first_creation_time, aliases, content_hash FROM new_data
		ON CONFLICT (doc_type, identifier) DO UPDATE SET
			title=EXCLUDED.title, title_lower=EXCLUDED.title_lower, account_type=EXCLUDED.account_type,
			type=EXCLUDED.type, first_creation_time=EXCLUDED.first_creation_time,
			aliases=EXCLUDED.aliases, content_hash=EXCLUDED.content_hash
		WHERE u.content_hash <> EXCLUDED.content_hash`, doc); err != nil {
		return st, err
	}
	_, err := tx.Exec(ctx, "DROP TABLE new_data")
	return st, err
}

type archiveUser struct {
	XMLName           xml.Name `xml:"User"`
	Identifier        string
	Title             string
	AccountType       string `xml:",omitempty"`
	Type              string `xml:",omitempty"`
	FirstCreationTime string
	Aliases           []archiveAlias `xml:"Aliases>Alias"`
}

type archiveAlias struct {
	Name         string `json:"name"`
	Type         string `json:"type"`
	CreationTime string `json:"creationTime"`
}

// writeArchives belge türü başına tam listeyi XML.GZ üretir, eskileri siler.
func (a *App) writeArchives(ctx context.Context) error {
	dir := filepath.Join(a.cfg.DataDir, "archives")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, doc := range docTypes {
		if err := a.writeArchive(ctx, dir, doc); err != nil {
			return fmt.Errorf("%s arşivi: %w", doc, err)
		}
	}
	rows, err := a.db.Query(ctx, "DELETE FROM archive_files WHERE created_at < "+nowTR+" - make_interval(days => $1) RETURNING file_name", a.cfg.ArchiveDays)
	if err != nil {
		return err
	}
	old, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range old {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (a *App) writeArchive(ctx context.Context, dir, doc string) (err error) {
	name := fmt.Sprintf("%s_users_%s.xml.gz", doc, time.Now().Format("2006-01-02_150405.000"))
	path := filepath.Join(dir, name)
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() {
		f.Close()
		if err != nil {
			os.Remove(path)
		}
	}()
	gz := gzip.NewWriter(f)
	if _, err := fmt.Fprintf(gz, "%s<GibUserList documentType=%q generatedAt=%q>", xml.Header, doc, time.Now().Format(time.RFC3339)); err != nil {
		return err
	}
	enc := xml.NewEncoder(gz)

	rows, err := a.db.Query(ctx, `SELECT identifier, title, coalesce(account_type,''), coalesce(type,''),
		first_creation_time, aliases FROM gib_users WHERE doc_type=$1 ORDER BY identifier`, doc)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var u archiveUser
		var first time.Time
		var aliases []byte
		if err := rows.Scan(&u.Identifier, &u.Title, &u.AccountType, &u.Type, &first, &aliases); err != nil {
			return err
		}
		u.FirstCreationTime = first.Format(timeLayouts[0])
		if err := json.Unmarshal(aliases, &u.Aliases); err != nil {
			return err
		}
		if err := enc.Encode(u); err != nil {
			return err
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := io.WriteString(gz, "</GibUserList>"); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	_, err = a.db.Exec(ctx, "INSERT INTO archive_files VALUES ($1,$2,$3,$4,"+nowTR+")", name, doc, info.Size(), count)
	return err
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
