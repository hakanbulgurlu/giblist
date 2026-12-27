package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// LocalTime saat dilimsiz (Türkiye saati) zaman.
type LocalTime struct{ time.Time }

func (t LocalTime) MarshalJSON() ([]byte, error) {
	return []byte(`"` + t.Format(timeLayouts[0]) + `"`), nil
}

// Scan pgx timestamp değerini okur; NULL için hedef *LocalTime nil kalır.
func (t *LocalTime) Scan(v any) error {
	tm, ok := v.(time.Time)
	if !ok {
		return fmt.Errorf("zaman bekleniyordu: %T", v)
	}
	t.Time = tm
	return nil
}

type User struct {
	Identifier        string          `json:"identifier"`
	Title             string          `json:"title"`
	AccountType       *string         `json:"accountType"`
	Type              *string         `json:"type"`
	FirstCreationTime LocalTime       `json:"firstCreationTime"`
	Aliases           json.RawMessage `json:"aliases"`
}

const userCols = "identifier, title, account_type, type, first_creation_time, aliases"

func scanUser(row pgx.CollectableRow) (User, error) {
	var u User
	err := row.Scan(&u.Identifier, &u.Title, &u.AccountType, &u.Type, &u.FirstCreationTime.Time, &u.Aliases)
	return u, err
}

func (a *App) queryUsers(ctx context.Context, sql string, args ...any) ([]User, error) {
	rows, err := a.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	users, err := pgx.CollectRows(rows, scanUser)
	if users == nil {
		users = []User{}
	}
	return users, err
}

type cacheEntry struct {
	user    User
	expires time.Time
}

func (a *App) clearCache() { a.cache.Clear() }

// lookup VKN/TCKN ile tek kayıt; tarih filtresi yoksa 60 dk önbelleklenir.
func (a *App) lookup(ctx context.Context, doc, id string, before *time.Time) (*User, error) {
	key := doc + ":" + id
	if before == nil {
		if v, ok := a.cache.Load(key); ok && time.Now().Before(v.(cacheEntry).expires) {
			a.metrics.cacheHit.Add(1)
			u := v.(cacheEntry).user
			return &u, nil
		}
		a.metrics.cacheMiss.Add(1)
	}
	users, err := a.queryUsers(ctx, "SELECT "+userCols+` FROM gib_users
		WHERE doc_type=$1 AND identifier=$2 AND ($3::timestamp IS NULL OR first_creation_time <= $3)`, doc, id, before)
	if err != nil || len(users) == 0 {
		return nil, err
	}
	if before == nil {
		a.cache.Store(key, cacheEntry{users[0], time.Now().Add(time.Hour)})
	}
	return &users[0], nil
}

// likePattern arama metnindeki LIKE joker karakterlerini etkisizleştirir.
func likePattern(s string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s) + "%"
}

const searchWhere = ` (title_lower LIKE $1 OR identifier LIKE $2) `

type searchResult struct {
	Items      []User `json:"items"`
	TotalCount int    `json:"totalCount"`
	Page       int    `json:"page"`
	PageSize   int    `json:"pageSize"`
}

func (a *App) search(ctx context.Context, doc, q string, page, size int) (searchResult, error) {
	res := searchResult{Page: page, PageSize: size}
	title, id := likePattern(lowerTR(q)), likePattern(q)
	if err := a.db.QueryRow(ctx, "SELECT count(*) FROM gib_users WHERE doc_type=$3 AND"+searchWhere, title, id, doc).Scan(&res.TotalCount); err != nil {
		return res, err
	}
	var err error
	res.Items, err = a.queryUsers(ctx, "SELECT "+userCols+" FROM gib_users WHERE doc_type=$3 AND"+searchWhere+
		"ORDER BY title_lower, identifier LIMIT $4 OFFSET $5", title, id, doc, size, (page-1)*size)
	return res, err
}

type combinedUser struct {
	Identifier string `json:"identifier"`
	Title      string `json:"title"`
	EInvoice   *User  `json:"einvoice"`
	EDespatch  *User  `json:"edespatch"`
}

type combinedResult struct {
	Items      []combinedUser `json:"items"`
	TotalCount int            `json:"totalCount"`
	Page       int            `json:"page"`
	PageSize   int            `json:"pageSize"`
}

// combined arayüz için e-Fatura ve e-İrsaliye sonuçlarını mükellef bazında birleştirir.
func (a *App) combined(ctx context.Context, q string, page, size int) (combinedResult, error) {
	res := combinedResult{Items: []combinedUser{}, Page: page, PageSize: size}
	title, id := likePattern(lowerTR(q)), likePattern(q)
	if err := a.db.QueryRow(ctx, "SELECT count(DISTINCT identifier) FROM gib_users WHERE"+searchWhere, title, id).Scan(&res.TotalCount); err != nil {
		return res, err
	}
	rows, err := a.db.Query(ctx, "SELECT identifier, max(title) FROM gib_users WHERE"+searchWhere+
		"GROUP BY identifier ORDER BY min(title_lower), identifier LIMIT $3 OFFSET $4", title, id, size, (page-1)*size)
	if err != nil {
		return res, err
	}
	var item combinedUser
	ids := []string{}
	if _, err := pgx.ForEachRow(rows, []any{&item.Identifier, &item.Title}, func() error {
		res.Items = append(res.Items, item)
		ids = append(ids, item.Identifier)
		return nil
	}); err != nil {
		return res, err
	}
	for _, doc := range docTypes {
		users, err := a.queryUsers(ctx, "SELECT "+userCols+" FROM gib_users WHERE doc_type=$1 AND identifier=ANY($2)", doc, ids)
		if err != nil {
			return res, err
		}
		for _, u := range users {
			for i := range res.Items {
				if res.Items[i].Identifier != u.Identifier {
					continue
				}
				if doc == docInvoice {
					res.Items[i].EInvoice = &u
				} else {
					res.Items[i].EDespatch = &u
				}
			}
		}
	}
	return res, nil
}

type Change struct {
	Identifier        string          `json:"identifier"`
	ChangeType        string          `json:"changeType"`
	ChangedAt         LocalTime       `json:"changedAt"`
	Title             *string         `json:"title"`
	AccountType       *string         `json:"accountType"`
	Type              *string         `json:"type"`
	FirstCreationTime *LocalTime      `json:"firstCreationTime"`
	Aliases           json.RawMessage `json:"aliases"`
}

type changesResult struct {
	Changes    []Change  `json:"changes"`
	TotalCount int       `json:"totalCount"`
	Page       int       `json:"page"`
	PageSize   int       `json:"pageSize"`
	Until      LocalTime `json:"until"`
}

var errExpired = errors.New("retention süresi dışında")

func (a *App) changes(ctx context.Context, doc string, since time.Time, until *time.Time, page, size int) (changesResult, error) {
	res := changesResult{Changes: []Change{}, Page: page, PageSize: size}
	var now time.Time
	if err := a.db.QueryRow(ctx, "SELECT "+nowTR).Scan(&now); err != nil {
		return res, err
	}
	if since.Before(now.AddDate(0, 0, -a.cfg.ChangeRetention)) {
		return res, errExpired
	}
	res.Until.Time = now
	if until != nil && until.Before(now) {
		res.Until.Time = *until
	}
	const where = " FROM gib_changelog WHERE doc_type=$1 AND changed_at>$2 AND changed_at<=$3 "
	if err := a.db.QueryRow(ctx, "SELECT count(*)"+where, doc, since, res.Until.Time).Scan(&res.TotalCount); err != nil {
		return res, err
	}
	rows, err := a.db.Query(ctx, "SELECT identifier, change_type, changed_at, title, account_type, type, first_creation_time, aliases"+
		where+"ORDER BY changed_at, id LIMIT $4 OFFSET $5", doc, since, res.Until.Time, size, (page-1)*size)
	if err != nil {
		return res, err
	}
	var c Change
	_, err = pgx.ForEachRow(rows, []any{&c.Identifier, &c.ChangeType, &c.ChangedAt.Time, &c.Title, &c.AccountType, &c.Type, &c.FirstCreationTime, &c.Aliases}, func() error {
		res.Changes = append(res.Changes, c)
		c = Change{}
		return nil
	})
	return res, err
}

type Status struct {
	Status        string     `json:"lastSyncStatus"`
	Syncing       bool       `json:"syncing"`
	LastSyncAt    *LocalTime `json:"lastSyncAt"`
	LastAttemptAt *LocalTime `json:"lastAttemptAt"`
	LastFailureAt *LocalTime `json:"lastFailureAt"`
	Error         *string    `json:"lastSyncError"`
	DurationMs    int64      `json:"lastSyncDurationMs"`
	PkRecords     int        `json:"pkRecords"`
	GbRecords     int        `json:"gbRecords"`
	EInvoice      int        `json:"eInvoiceUserCount"`
	EDespatch     int        `json:"eDespatchUserCount"`
	Source        string     `json:"source"`
}

func (a *App) status(ctx context.Context) (Status, error) {
	s := Status{Syncing: a.syncing.Load(), Source: a.cfg.PkURL}
	err := a.db.QueryRow(ctx, `SELECT status, last_sync_at, last_attempt_at, last_failure_at, error, duration_ms, pk_records, gb_records,
		(SELECT count(*) FROM gib_users WHERE doc_type='einvoice'),
		(SELECT count(*) FROM gib_users WHERE doc_type='edespatch')
		FROM sync_meta`).Scan(&s.Status, &s.LastSyncAt, &s.LastAttemptAt, &s.LastFailureAt, &s.Error,
		&s.DurationMs, &s.PkRecords, &s.GbRecords, &s.EInvoice, &s.EDespatch)
	return s, err
}
