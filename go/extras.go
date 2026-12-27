package main

// HMAC doğrulama, webhook bildirimleri ve Prometheus metrikleri.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"
)

func sign(secret, data string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(data))
	return hex.EncodeToString(m.Sum(nil))
}

// authorized AUTH_ENABLED=true iken X-Access-Key / X-Timestamp / X-Signature doğrular.
func (a *App) authorized(r *http.Request) bool {
	if !a.cfg.AuthEnabled {
		return true
	}
	client, ok := a.cfg.AuthClients[r.Header.Get("X-Access-Key")]
	ts := r.Header.Get("X-Timestamp")
	epoch, err := strconv.ParseInt(ts, 10, 64)
	if !ok || err != nil || math.Abs(float64(time.Now().Unix()-epoch)) > 300 {
		return false
	}
	want := sign(client.Secret, r.Method+"\n"+r.URL.RequestURI()+"\n"+ts)
	return hmac.Equal([]byte(want), []byte(r.Header.Get("X-Signature")))
}

// notify hatası ana akışı engellemez.
func (a *App) notify(event, summary string, payload map[string]any) {
	post := func(url string, body any, secret string) {
		data, err := json.Marshal(body)
		if err != nil {
			slog.Warn("webhook", "err", err)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
		if err != nil {
			slog.Warn("webhook", "err", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Webhook-Event", event)
		if secret != "" {
			req.Header.Set("X-Webhook-Signature", "sha256="+sign(secret, string(data)))
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			slog.Warn("webhook gönderilemedi", "olay", event, "err", err)
			return
		}
		res.Body.Close()
	}
	if a.cfg.SlackURL != "" {
		go post(a.cfg.SlackURL, map[string]string{"text": "[" + event + "] " + summary}, "")
	}
	if a.cfg.HookURL != "" {
		go post(a.cfg.HookURL, map[string]any{"eventType": event, "summary": summary, "payload": payload}, a.cfg.HookSecret)
	}
}

type metrics struct {
	queries, queryErrors, cacheHit, cacheMiss, syncOK, syncFail atomic.Int64
}

func (a *App) writeMetrics(w io.Writer, s Status) {
	m := &a.metrics
	for _, kv := range []struct {
		name string
		v    int64
	}{
		{"queries_total", m.queries.Load()},
		{"queries_errors_total", m.queryErrors.Load()},
		{"cache_hits_total", m.cacheHit.Load()},
		{"cache_misses_total", m.cacheMiss.Load()},
		{`sync_total{status="success"}`, m.syncOK.Load()},
		{`sync_total{status="failure"}`, m.syncFail.Load()},
		{"users_einvoice_count", int64(s.EInvoice)},
		{"users_edespatch_count", int64(s.EDespatch)},
		{"sync_last_duration_milliseconds", s.DurationMs},
	} {
		fmt.Fprintf(w, "gibuserlist_%s %d\n", kv.name, kv.v)
	}
}
