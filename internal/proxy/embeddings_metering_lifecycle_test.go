package proxy

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/keypool"
	"github.com/solvela/muniu/internal/metering"
	"github.com/solvela/muniu/internal/store"
)

func TestEmbeddings_计量按attempt顺序及时提交(t *testing.T) {
	secondStarted := make(chan struct{})
	secondRelease := make(chan struct{})
	var releaseOnce sync.Once
	releaseSecond := func() { releaseOnce.Do(func() { close(secondRelease) }) }
	defer releaseSecond()

	firstUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"temporary failure"}}`)
	}))
	defer firstUpstream.Close()
	secondUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(secondStarted)
		<-secondRelease
		_, _ = io.WriteString(w, `{"data":[],"model":"upstream-b","usage":{"prompt_tokens":2,"total_tokens":2}}`)
	}))
	defer secondUpstream.Close()

	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "embeddings.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	pipeline := metering.NewPipeline(context.Background(), db, metering.Options{
		Interval: time.Hour, Batch: 1,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { _ = pipeline.Close() })

	registry := adapter.NewRegistry()
	registry.Register("a", adapter.NewOpenAI(firstUpstream.URL, ""))
	registry.Register("b", adapter.NewOpenAI(secondUpstream.URL, ""))
	proxy := New(Config{
		Registry: registry,
		Routes: map[string][]config.Candidate{
			"alias": {
				{Provider: "a", Model: "upstream-a", Priority: 0, Weight: 1},
				{Provider: "b", Model: "upstream-b", Priority: 1, Weight: 1},
			},
		},
		Pools: map[string]*keypool.Pool{
			"a": keypool.NewPool([]keypool.KeyInput{{ID: "a-key", Value: "a-secret", Weight: 1}}),
			"b": keypool.NewPool([]keypool.KeyInput{{ID: "b-key", Value: "b-secret", Weight: 1}}),
		},
		Pipeline: pipeline,
		Timeouts: Timeouts{Dial: time.Second, FirstToken: 5 * time.Second},
		RandIntn: func(int) int { return 0 },
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/embeddings",
		strings.NewReader(`{"model":"alias","input":"hello"}`))
	recorder := httptest.NewRecorder()
	requestStarted := time.Now()
	requestDone := make(chan struct{})
	go func() {
		proxy.HandlerEmbeddings().ServeHTTP(recorder, request)
		close(requestDone)
	}()

	select {
	case <-secondStarted:
	case <-time.After(3 * time.Second):
		releaseSecond()
		t.Fatal("未进入第二次上游尝试")
	}

	firstRowSubmitted := false
	submitDeadline := time.Now().Add(800 * time.Millisecond)
	for time.Now().Before(submitDeadline) {
		var count int
		if err := db.QueryRowContext(context.Background(), `SELECT count(*) FROM usage_logs`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count == 1 {
			firstRowSubmitted = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	releaseSecond()
	select {
	case <-requestDone:
	case <-time.After(3 * time.Second):
		t.Fatal("embeddings 请求未结束")
	}
	if err := pipeline.Close(); err != nil {
		t.Fatal(err)
	}
	if !firstRowSubmitted {
		t.Fatal("第二次尝试仍在途时，首 attempt 计量行尚未提交")
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("次候选应成功: status=%d body=%s", recorder.Code, recorder.Body.String())
	}

	rows := queryEmbeddingLifecycleRows(t, db)
	if len(rows) != 2 {
		t.Fatalf("应为两次上游尝试各记一行: %+v", rows)
	}
	if rows[0].Provider != "a" || rows[0].Status != "error" ||
		rows[1].Provider != "b" || rows[1].Status != "ok" {
		t.Fatalf("计量行应按 attempt 顺序提交: %+v", rows)
	}
	if rows[0].TotalMs >= time.Since(requestStarted).Milliseconds()-150 {
		t.Fatalf("首 attempt 耗时不应包含后续尝试等待: first=%dms request=%dms",
			rows[0].TotalMs, time.Since(requestStarted).Milliseconds())
	}
}

func queryEmbeddingLifecycleRows(t *testing.T, db *sql.DB) []struct {
	Provider string
	Status   string
	TotalMs  int64
} {
	t.Helper()
	rows, err := db.QueryContext(context.Background(),
		`SELECT provider, status, latency_total_ms FROM usage_logs ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var result []struct {
		Provider string
		Status   string
		TotalMs  int64
	}
	for rows.Next() {
		var row struct {
			Provider string
			Status   string
			TotalMs  int64
		}
		if err := rows.Scan(&row.Provider, &row.Status, &row.TotalMs); err != nil {
			t.Fatal(err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}
