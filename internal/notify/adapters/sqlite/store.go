// Package sqlite stores the notifications of internal/notify and their
// sends in SQLite, on the notifications and notification_sends tables of
// migration 0011 (ADR 0017 decision 8).
package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	msqlite "modernc.org/sqlite"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

var _ notify.Repository = (*Store)(nil)

// sendColumns are the notification_sends columns scanSend reads, in order.
const sendColumns = `id, notification_id, channel, recipients, skipped_recipients, state, attempts,
last_error, created_at, updated_at, finished_at`

// loadSendQuery reads a send with its notification.
const loadSendQuery = `SELECT s.id, s.notification_id, s.channel, s.recipients, s.skipped_recipients, s.state,
s.attempts, s.last_error, s.created_at, s.updated_at, s.finished_at,
n.kind, n.title, n.severity, n.project, n.summary, n.link_path, n.created_by, n.created_at
FROM notification_sends s JOIN notifications n ON n.id = s.notification_id WHERE s.id = ?`

// latestSendQuery reads a channel's newest send in sent, retrying or
// failed, on the notification_sends_latest index. Its state list must stay
// the index's.
const latestSendQuery = `SELECT ` + sendColumns + `
FROM notification_sends WHERE channel = ? AND state IN ('sent', 'retrying', 'failed')
ORDER BY updated_at DESC, id DESC LIMIT 1`

// pendingQuery finds a send of a channel queued or retrying, on the
// notification_sends_pending index. Its state list must stay the index's.
const pendingQuery = `SELECT 1 FROM notification_sends WHERE channel = ? AND state IN ('queued', 'retrying') LIMIT 1`

// updateSendQuery changes a send only while it is not final (ADR 0017
// decision 9). A NULL state, skipped_recipients or finished_at keeps the
// stored one; last_error is replaced only when the flag is set.
const updateSendQuery = `UPDATE notification_sends SET
state = coalesce(?, state),
attempts = ?,
skipped_recipients = coalesce(?, skipped_recipients),
last_error = CASE WHEN ? THEN ? ELSE last_error END,
updated_at = ?,
finished_at = coalesce(?, finished_at)
WHERE id = ? AND state NOT IN ('sent', 'failed', 'skipped')`

// Store implements notify.Repository. Writes use the write transaction of
// the caller's Write (ADR 0005 §2); reads run in the caller's Write if ctx
// carries one, else on the reader pool. Its errors never quote row data:
// no recipient, title or other stored text.
type Store struct {
	db *platformsqlite.DB
}

// NewStore returns a notify repository on db.
func NewStore(db *platformsqlite.DB) *Store {
	return &Store{db: db}
}

// InsertNotification implements notify.Repository. "" in Severity,
// Project, LinkPath and CreatedBy is stored as NULL.
func (s *Store) InsertNotification(ctx context.Context, n notify.Notification, at time.Time) (int64, error) {
	if at.IsZero() {
		return 0, errors.New("notify store: insert notification: at must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, fmt.Errorf("notify store: insert notification: %w", err)
	}
	res, err := q.ExecContext(ctx,
		`INSERT INTO notifications (kind, title, severity, project, summary, link_path, created_at, created_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		n.Kind, n.Title, nullString(n.Severity), nullString(n.Project), n.Summary, nullString(n.LinkPath), at,
		nullString(n.CreatedBy))
	if err != nil {
		return 0, fmt.Errorf("notify store: insert notification: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("notify store: insert notification: %w", err)
	}
	return id, nil
}

// InsertSend implements notify.Repository. A nil recipients is stored as
// [].
func (s *Store) InsertSend(ctx context.Context, notificationID int64, ch notify.Channel, recipients []string,
	at time.Time,
) (int64, error) {
	if at.IsZero() {
		return 0, errors.New("notify store: insert send: at must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, fmt.Errorf("notify store: insert send: %w", err)
	}
	if recipients == nil {
		recipients = []string{}
	}
	rcpts, err := json.Marshal(recipients)
	if err != nil {
		return 0, errors.New("notify store: insert send: cannot encode the recipients")
	}
	res, err := q.ExecContext(ctx,
		`INSERT INTO notification_sends (notification_id, channel, recipients, skipped_recipients, state, attempts,
		 last_error, created_at, updated_at, finished_at) VALUES (?, ?, ?, '[]', ?, 0, NULL, ?, ?, NULL)`,
		notificationID, string(ch), string(rcpts), string(notify.StateQueued), at, at)
	if err != nil {
		return 0, fmt.Errorf("notify store: insert send: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("notify store: insert send: %w", err)
	}
	return id, nil
}

// LoadSend implements notify.Repository.
func (s *Store) LoadSend(ctx context.Context, id int64) (notify.Loaded, bool, error) {
	var (
		l                     notify.Loaded
		severity, project     sql.NullString
		linkPath, createdBy   sql.NullString
		notificationCreatedAt int64
	)
	row := s.db.Querier(ctx).QueryRowContext(ctx, loadSendQuery, id)
	sr, err := scanSendRow(row,
		&l.Notification.Kind, &l.Notification.Title, &severity, &project, &l.Notification.Summary, &linkPath,
		&createdBy, &notificationCreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return notify.Loaded{}, false, nil
	}
	if err != nil {
		return notify.Loaded{}, false, fmt.Errorf("notify store: load send %d: %w", id, err)
	}
	l.Send, err = sr.send()
	if err != nil {
		return notify.Loaded{}, false, fmt.Errorf("notify store: load send %d: %w", id, err)
	}
	l.Notification.Severity = severity.String
	l.Notification.Project = project.String
	l.Notification.LinkPath = linkPath.String
	l.Notification.CreatedBy = createdBy.String
	l.NotificationCreatedAt = fromMilli(notificationCreatedAt)
	return l, true, nil
}

// UpdateSend implements notify.Repository: one UPDATE guarded by the
// send not being final, so a final send never changes. A nil Skipped or
// LastError, or a State of "", keeps the stored value; finished_at is set
// to At only when the new state is final. last_error "" is stored as
// NULL.
func (s *Store) UpdateSend(ctx context.Context, u notify.SendUpdate) (bool, error) {
	if u.At.IsZero() {
		return false, errors.New("notify store: update send: at must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return false, fmt.Errorf("notify store: update send: %w", err)
	}
	var state, finished, skipped, lastErr any
	if u.State != "" {
		state = string(u.State)
		if u.State.Final() {
			finished = u.At
		}
	}
	if u.Skipped != nil {
		b, err := json.Marshal(u.Skipped)
		if err != nil {
			return false, errors.New("notify store: update send: cannot encode the skipped recipients")
		}
		skipped = string(b)
	}
	if u.LastError != nil {
		lastErr = nullString(*u.LastError)
	}
	res, err := q.ExecContext(ctx, updateSendQuery,
		state, u.Attempts, skipped, u.LastError != nil, lastErr, u.At, finished, u.ID)
	if err != nil {
		return false, fmt.Errorf("notify store: update send %d: %w", u.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("notify store: update send %d: %w", u.ID, err)
	}
	return n > 0, nil
}

// ChannelState implements notify.Repository. It reads the latest send
// and the pending flag from one state: in the caller's Write when ctx
// carries one, else in one read transaction on the reader pool.
func (s *Store) ChannelState(ctx context.Context, ch notify.Channel) (notify.ChannelRow, error) {
	if q, err := s.db.WriteTx(ctx); err == nil {
		return channelState(ctx, q, ch)
	}
	tx, err := s.db.Reader().BeginTx(ctx, nil)
	if err != nil {
		return notify.ChannelRow{}, fmt.Errorf("notify store: channel state: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return channelState(ctx, tx, ch)
}

// channelState reads the state of ch with q.
func channelState(ctx context.Context, q platformsqlite.Querier, ch notify.Channel) (notify.ChannelRow, error) {
	var out notify.ChannelRow
	sr, err := scanSendRow(q.QueryRowContext(ctx, latestSendQuery, string(ch)))
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return notify.ChannelRow{}, fmt.Errorf("notify store: channel state: latest: %w", err)
	default:
		send, err := sr.send()
		if err != nil {
			return notify.ChannelRow{}, fmt.Errorf("notify store: channel state: latest: %w", err)
		}
		out.Latest = &send
	}
	var one int
	err = q.QueryRowContext(ctx, pendingQuery, string(ch)).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return notify.ChannelRow{}, fmt.Errorf("notify store: channel state: pending: %w", scanErr(err))
	default:
		out.Pending = true
	}
	return out, nil
}

// sendRow is a notification_sends row as stored.
type sendRow struct {
	id, notificationID           int64
	channel, recipients, skipped string
	state                        string
	attempts                     int
	lastError                    sql.NullString
	createdAt, updatedAt         int64
	finishedAt                   sql.NullInt64
}

// scanSendRow scans the send columns of row, in sendColumns order, then
// extra.
func scanSendRow(row *sql.Row, extra ...any) (sendRow, error) {
	var r sendRow
	dest := append([]any{
		&r.id, &r.notificationID, &r.channel, &r.recipients, &r.skipped, &r.state, &r.attempts,
		&r.lastError, &r.createdAt, &r.updatedAt, &r.finishedAt,
	}, extra...)
	if err := row.Scan(dest...); err != nil {
		return sendRow{}, scanErr(err)
	}
	return r, nil
}

// send converts r. Its errors name the send id and the column, never the
// stored text.
func (r sendRow) send() (notify.Send, error) {
	ch, ok := notify.ParseChannel(r.channel)
	if !ok {
		return notify.Send{}, fmt.Errorf("send %d has an unknown channel", r.id)
	}
	state := notify.State(r.state)
	switch state {
	case notify.StateQueued, notify.StateRetrying, notify.StateSent, notify.StateFailed, notify.StateSkipped:
	default:
		return notify.Send{}, fmt.Errorf("send %d has an unknown state", r.id)
	}
	recipients := []string{}
	if err := json.Unmarshal([]byte(r.recipients), &recipients); err != nil || recipients == nil {
		return notify.Send{}, fmt.Errorf("send %d has malformed recipients", r.id)
	}
	skipped := []notify.Skipped{}
	if err := json.Unmarshal([]byte(r.skipped), &skipped); err != nil || skipped == nil {
		return notify.Send{}, fmt.Errorf("send %d has malformed skipped recipients", r.id)
	}
	return notify.Send{
		ID:             r.id,
		NotificationID: r.notificationID,
		Channel:        ch,
		Recipients:     recipients,
		Skipped:        skipped,
		State:          state,
		Attempts:       r.attempts,
		LastError:      r.lastError.String,
		CreatedAt:      fromMilli(r.createdAt),
		UpdatedAt:      fromMilli(r.updatedAt),
		FinishedAt:     fromNullMilli(r.finishedAt),
	}, nil
}

// errUnreadableRow replaces a Scan error that may quote a stored value.
var errUnreadableRow = errors.New("unreadable row")

// scanErr returns err when it is one whose text holds no stored value:
// sql.ErrNoRows, a done transaction or connection, a context error or an
// SQLite error. Any other error, such as database/sql's conversion error,
// which quotes the value, becomes errUnreadableRow.
func scanErr(err error) error {
	var se *msqlite.Error
	switch {
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, sql.ErrTxDone), errors.Is(err, sql.ErrConnDone),
		errors.Is(err, store.ErrWriteTxDone), errors.Is(err, context.Canceled),
		errors.Is(err, context.DeadlineExceeded), errors.As(err, &se):
		return err
	}
	return errUnreadableRow
}

// nullString binds s, or NULL when s is "".
func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// fromMilli converts a stored time (ADR 0005 §1).
func fromMilli(v int64) time.Time {
	return time.UnixMilli(v).UTC()
}

// fromNullMilli converts a nullable stored time; NULL is nil.
func fromNullMilli(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := fromMilli(v.Int64)
	return &t
}
