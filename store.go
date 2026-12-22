package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	sdk "github.com/apito-io/go-apito-plugin-sdk"
	"github.com/apito-io/go-apito-plugin-sdk/sqlitedb"
)

// maxEndpointsPerProject keeps one project from fanning an event out to hundreds of URLs.
const maxEndpointsPerProject = 20

// Endpoint is one webhook receiver of a project.
type Endpoint struct {
	ID          string   `json:"id"`
	URL         string   `json:"url"`
	Description string   `json:"description,omitempty"`
	Events      []string `json:"events"` // event types or families; empty = every event
	Active      bool     `json:"active"`
	Secret      string   `json:"secret"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at,omitempty"`
	LastStatus  int      `json:"last_status,omitempty"`
	LastAt      string   `json:"last_at,omitempty"`
	LastError   string   `json:"last_error,omitempty"`
	LastEventID string   `json:"last_event_id,omitempty"`
}

// Wants reports whether the endpoint takes this event type. A test.ping reaches every active endpoint.
func (e *Endpoint) Wants(eventType string) bool {
	if !e.Active {
		return false
	}
	if eventType == "test.ping" {
		return true
	}
	return len(e.Events) == 0 || sdk.MatchAnyEvent(e.Events, eventType)
}

// Public is the endpoint as the console sees it: the secret is masked.
func (e Endpoint) Public() map[string]interface{} {
	return map[string]interface{}{
		"id":            e.ID,
		"url":           e.URL,
		"description":   e.Description,
		"events":        nonNil(e.Events),
		"active":        e.Active,
		"secret_hint":   maskSecret(e.Secret),
		"created_at":    e.CreatedAt,
		"updated_at":    e.UpdatedAt,
		"last_status":   e.LastStatus,
		"last_at":       e.LastAt,
		"last_error":    e.LastError,
		"last_event_id": e.LastEventID,
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func maskSecret(s string) string {
	if len(s) <= 10 {
		return "whsec_…"
	}
	return "whsec_…" + s[len(s)-4:]
}

func newSecret() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "whsec_" + hex.EncodeToString(b), nil
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "wh_" + hex.EncodeToString(b)
}

// EndpointInput is a create or update from the console. Nil fields are unchanged on update.
type EndpointInput struct {
	URL         *string
	Description *string
	Events      []string
	EventsSet   bool
	Active      *bool
}

// Store keeps endpoints in webhooks.db in the plugin's data folder. The engine
// backs that file up as plugin data and stops the plugin while restoring it.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

const endpointColumns = `id, url, description, events, active, secret, created_at, updated_at,
	last_status, last_at, last_error, last_event_id`

var storeMigrations = []sqlitedb.Migration{
	{Version: 1, Name: "endpoints", SQL: `CREATE TABLE endpoints (
		id TEXT PRIMARY KEY,
		project_id TEXT NOT NULL,
		url TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		events TEXT NOT NULL DEFAULT '[]',
		active INTEGER NOT NULL DEFAULT 1,
		secret TEXT NOT NULL,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL DEFAULT '',
		last_status INTEGER NOT NULL DEFAULT 0,
		last_at TEXT NOT NULL DEFAULT '',
		last_error TEXT NOT NULL DEFAULT '',
		last_event_id TEXT NOT NULL DEFAULT ''
	);
	CREATE INDEX endpoints_project ON endpoints(project_id, created_at);`},
}

// legacyFile is where earlier builds kept endpoints. It is imported once, then renamed.
const legacyFile = "endpoints.json"

var errEndpointNotFound = errors.New("endpoint not found")

// OpenStore opens (or starts) webhooks.db in dir and imports a legacy endpoints.json.
func OpenStore(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("no data folder")
	}
	ctx := context.Background()
	db, err := sqlitedb.OpenWith(ctx, "webhooks", sqlitedb.Options{Dir: dir}, storeMigrations...)
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, now: time.Now}
	if err := s.importLegacy(ctx, filepath.Join(dir, legacyFile)); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// importLegacy copies endpoints.json into the database once and renames the file,
// so a restart never imports it twice. Rows already present are kept.
func (s *Store) importLegacy(ctx context.Context, path string) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var legacy struct {
		Projects map[string][]*Endpoint `json:"projects"`
	}
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	for pid, list := range legacy.Projects {
		for _, e := range list {
			if e == nil || e.ID == "" {
				continue
			}
			if err := insertEndpoint(ctx, tx, `INSERT OR IGNORE`, pid, e); err != nil {
				return fmt.Errorf("import %s: %w", e.ID, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return os.Rename(path, path+".imported")
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type scanner interface{ Scan(dest ...any) error }

func insertEndpoint(ctx context.Context, x execer, verb, projectID string, e *Endpoint) error {
	evs, err := json.Marshal(nonNil(e.Events))
	if err != nil {
		return err
	}
	_, err = x.ExecContext(ctx, verb+` INTO endpoints (project_id, `+endpointColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		projectID, e.ID, e.URL, e.Description, string(evs), e.Active, e.Secret, e.CreatedAt, e.UpdatedAt,
		e.LastStatus, e.LastAt, e.LastError, e.LastEventID)
	return err
}

func scanEndpoint(r scanner) (Endpoint, error) {
	var e Endpoint
	var evs string
	if err := r.Scan(&e.ID, &e.URL, &e.Description, &evs, &e.Active, &e.Secret, &e.CreatedAt, &e.UpdatedAt,
		&e.LastStatus, &e.LastAt, &e.LastError, &e.LastEventID); err != nil {
		return Endpoint{}, err
	}
	if err := json.Unmarshal([]byte(evs), &e.Events); err != nil {
		return Endpoint{}, fmt.Errorf("endpoint %s events: %w", e.ID, err)
	}
	e.Events = nonNil(e.Events)
	return e, nil
}

func (s *Store) stamp() string { return s.now().UTC().Format(time.RFC3339) }

// List returns a project's endpoints, oldest first.
func (s *Store) List(projectID string) []Endpoint {
	out := []Endpoint{}
	rows, err := s.db.Query(`SELECT `+endpointColumns+` FROM endpoints WHERE project_id = ? ORDER BY created_at, id`, projectID)
	if err != nil {
		log.Printf("[%s] list endpoints: %v", pluginID, err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		e, err := scanEndpoint(rows)
		if err != nil {
			log.Printf("[%s] list endpoints: %v", pluginID, err)
			continue
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		log.Printf("[%s] list endpoints: %v", pluginID, err)
	}
	return out
}

// Get returns one endpoint.
func (s *Store) Get(projectID, id string) (Endpoint, bool) {
	e, err := s.get(context.Background(), s.db, projectID, id)
	return e, err == nil
}

func (s *Store) get(ctx context.Context, q querier, projectID, id string) (Endpoint, error) {
	e, err := scanEndpoint(q.QueryRowContext(ctx, `SELECT `+endpointColumns+` FROM endpoints WHERE project_id = ? AND id = ?`, projectID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Endpoint{}, errEndpointNotFound
	}
	return e, err
}

// Create adds an endpoint and returns it with its secret (shown once).
func (s *Store) Create(projectID string, in EndpointInput, check URLCheck) (Endpoint, error) {
	if projectID == "" {
		return Endpoint{}, errors.New("project is required")
	}
	if in.URL == nil {
		return Endpoint{}, errors.New("url is required")
	}
	u, err := normalizeURL(*in.URL, check)
	if err != nil {
		return Endpoint{}, err
	}
	evs, err := normalizeEvents(in.Events)
	if err != nil {
		return Endpoint{}, err
	}
	secret, err := newSecret()
	if err != nil {
		return Endpoint{}, err
	}
	e := &Endpoint{ID: newID(), URL: u, Events: evs, Active: true, Secret: secret, CreatedAt: s.stamp()}
	if in.Description != nil {
		e.Description = strings.TrimSpace(*in.Description)
	}
	if in.Active != nil {
		e.Active = *in.Active
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil) // IMMEDIATE: the count and the insert can't race
	if err != nil {
		return Endpoint{}, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM endpoints WHERE project_id = ?`, projectID).Scan(&n); err != nil {
		return Endpoint{}, err
	}
	if n >= maxEndpointsPerProject {
		return Endpoint{}, fmt.Errorf("a project can have at most %d endpoints", maxEndpointsPerProject)
	}
	if err := insertEndpoint(ctx, tx, `INSERT`, projectID, e); err != nil {
		return Endpoint{}, err
	}
	if err := tx.Commit(); err != nil {
		return Endpoint{}, err
	}
	return *e, nil
}

// Update changes url, description, events or the active switch.
func (s *Store) Update(projectID, id string, in EndpointInput, check URLCheck) (Endpoint, error) {
	var u string
	if in.URL != nil {
		var err error
		if u, err = normalizeURL(*in.URL, check); err != nil {
			return Endpoint{}, err
		}
	}
	var evs []string
	if in.EventsSet {
		var err error
		if evs, err = normalizeEvents(in.Events); err != nil {
			return Endpoint{}, err
		}
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Endpoint{}, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	e, err := s.get(ctx, tx, projectID, id)
	if err != nil {
		return Endpoint{}, err
	}
	if in.URL != nil {
		e.URL = u
	}
	if in.Description != nil {
		e.Description = strings.TrimSpace(*in.Description)
	}
	if in.EventsSet {
		e.Events = evs
	}
	if in.Active != nil {
		e.Active = *in.Active
	}
	e.UpdatedAt = s.stamp()
	raw, err := json.Marshal(nonNil(e.Events))
	if err != nil {
		return Endpoint{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE endpoints SET url = ?, description = ?, events = ?, active = ?, updated_at = ?
		WHERE project_id = ? AND id = ?`, e.URL, e.Description, string(raw), e.Active, e.UpdatedAt, projectID, id); err != nil {
		return Endpoint{}, err
	}
	if err := tx.Commit(); err != nil {
		return Endpoint{}, err
	}
	return e, nil
}

// Rotate gives the endpoint a new secret and returns it (shown once).
func (s *Store) Rotate(projectID, id string) (Endpoint, error) {
	secret, err := newSecret()
	if err != nil {
		return Endpoint{}, err
	}
	res, err := s.db.Exec(`UPDATE endpoints SET secret = ?, updated_at = ? WHERE project_id = ? AND id = ?`,
		secret, s.stamp(), projectID, id)
	if err != nil {
		return Endpoint{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Endpoint{}, errEndpointNotFound
	}
	return s.get(context.Background(), s.db, projectID, id)
}

// Delete removes an endpoint.
func (s *Store) Delete(projectID, id string) error {
	res, err := s.db.Exec(`DELETE FROM endpoints WHERE project_id = ? AND id = ?`, projectID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errEndpointNotFound
	}
	return nil
}

// Record notes the outcome of the last delivery to an endpoint.
func (s *Store) Record(projectID, id, eventID string, status int, deliveryErr error) {
	msg := ""
	if deliveryErr != nil {
		msg = truncate(deliveryErr.Error(), 300)
	}
	if _, err := s.db.Exec(`UPDATE endpoints SET last_status = ?, last_at = ?, last_event_id = ?, last_error = ?
		WHERE project_id = ? AND id = ?`, status, s.stamp(), eventID, msg, projectID, id); err != nil {
		log.Printf("[%s] record delivery: %v", pluginID, err)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func normalizeEvents(in []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, raw := range in {
		p := strings.TrimSpace(raw)
		if p == "" || seen[p] {
			continue
		}
		if !validPattern(p) {
			return nil, fmt.Errorf("%q is not an event type or family (such as invoice.paid or invoice.*)", p)
		}
		seen[p] = true
		out = append(out, p)
	}
	if seen["*"] {
		return []string{}, nil // every event
	}
	return out, nil
}

func validPattern(p string) bool {
	if p == "*" {
		return true
	}
	base := strings.TrimSuffix(p, ".*")
	if base == "" {
		return false
	}
	for _, part := range strings.Split(base, ".") {
		if part == "" {
			return false
		}
		for _, r := range part {
			if !(r == '_' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
				return false
			}
		}
	}
	return true
}

func normalizeURL(raw string, check URLCheck) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("enter a full URL, such as https://example.com/hooks/apito")
	}
	if u.User != nil {
		return "", errors.New("put credentials in the receiver, not in the URL")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !check.AllowHTTP {
			return "", errors.New("the URL must use https")
		}
	default:
		return "", errors.New("the URL must use https")
	}
	if len(raw) > 2048 {
		return "", errors.New("the URL is too long")
	}
	return u.String(), nil
}
