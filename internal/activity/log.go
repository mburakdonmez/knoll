package activity

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/mburakdonmez/knoll/internal/hostinfo"
	"github.com/mburakdonmez/knoll/internal/model"
)

// Chains of a den log. Retention and deletes remove only the oldest
// entries of one chain, so each chain stays contiguous.
const (
	chainBasic = iota
	chainDetailed
	chainLog
	numChains
)

var chainNames = [numChains]string{"basic", "detailed", "log"}

// DeletedKeep is how long the log of a deleted den stays.
const DeletedKeep = 7 * 24 * time.Hour

// Defaults of the node when nothing is saved.
var Defaults = model.ActivitySettings{
	Mode:                  model.ActivityBasic,
	BasicRetentionDays:    30,
	BasicMaxMB:            50,
	DetailedRetentionDays: 7,
	DetailedMaxMB:         1024,
}

// Estimate is the measured disk use of detailed mode (docs/activity.md).
var Estimate = model.ActivityEstimate{DesktopMBPerHour: 2, TerminalMBPerHour: 0.5}

// rowOverhead is the measured SQLite page and index cost of one entry.
const rowOverhead = 200

// diskLowPct pauses detailed logging below this free disk share.
const diskLowPct = 5.0

// ErrUnknown is returned for a den the log does not know.
var ErrUnknown = errors.New("no activity log for this den")

const schema = `
CREATE TABLE IF NOT EXISTS events (
	den  TEXT NOT NULL,
	seq     INTEGER NOT NULL,
	chain   INTEGER NOT NULL,
	cseq    INTEGER NOT NULL,
	ts      INTEGER NOT NULL,
	grp     TEXT NOT NULL,
	action  TEXT NOT NULL,
	actor   TEXT NOT NULL,
	session TEXT NOT NULL DEFAULT '',
	body    TEXT NOT NULL, -- the entry JSON in the format fmt (codec.go)
	size    INTEGER NOT NULL,
	hash    TEXT NOT NULL,
	fmt     INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (den, seq)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS events_chain ON events (den, chain, cseq);
CREATE INDEX IF NOT EXISTS events_ts ON events (den, ts);
CREATE TABLE IF NOT EXISTS chains (
	den      TEXT NOT NULL,
	chain       INTEGER NOT NULL,
	head_cseq   INTEGER NOT NULL,
	head_hash   TEXT NOT NULL,
	anchor_cseq INTEGER NOT NULL,
	anchor_hash TEXT NOT NULL,
	bytes       INTEGER NOT NULL,
	count       INTEGER NOT NULL,
	PRIMARY KEY (den, chain)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS dens (
	id         TEXT PRIMARY KEY,
	name       TEXT NOT NULL,
	link_id    TEXT NOT NULL DEFAULT '',
	settings   TEXT NOT NULL,
	seq        INTEGER NOT NULL DEFAULT 0,
	deleted_at INTEGER NOT NULL DEFAULT 0,
	paused     TEXT NOT NULL DEFAULT '',
	link_seq   INTEGER NOT NULL DEFAULT 0 -- the link sees only the entries after this seq (SetLink)
);
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);`

type chainState struct {
	headCseq   int64
	headHash   string
	anchorCseq int64
	anchorHash string
	bytes      int64
	count      int64
}

type denState struct {
	name     string
	link     string
	linkSeq  int64
	settings model.ActivitySettings
	seq      int64
	deleted  time.Time
	paused   string
	chains   [numChains]chainState
	unswept  bool  // rows up to the anchors can be left (sweep)
	dropped  int64 // detailed events dropped while the writer queue was full
}

// Options of Open.
type Options struct {
	Path string
	Now  func() time.Time
	// DiskBytes reads the free and total bytes of the log folder; nil uses hostinfo.
	DiskBytes func() (free, total uint64)
	Logger    *slog.Logger
	// PruneEvery is the retention period (0: 10 minutes; negative: only on demand).
	PruneEvery time.Duration
}

// Log is the activity log of a node. It is safe for concurrent use. One
// goroutine writes; Add never waits for the disk.
type Log struct {
	// Each user of the database has its own connections, so it never waits for a connection of another one.
	wdb       *sql.DB // the writer: one connection
	hdb       *sql.DB // the reads of the housekeeping: one connection
	db        *sql.DB // the reads of callers
	now       func() time.Time
	diskBytes func() (uint64, uint64)
	log       *slog.Logger

	ops     chan op
	done    chan struct{}
	ended   chan struct{} // closed when the writer ended
	closing atomic.Bool
	wg      sync.WaitGroup

	mu       sync.RWMutex
	dens     map[string]*denState
	defaults model.ActivitySettings
	diskLow  bool
	diskPct  float64
	waiters  map[string]chan struct{}
	kick     chan struct{}
	pending  map[string]bool
}

type op struct {
	ev   *model.ActivityEvent
	fn   func(tx *sql.Tx) error
	res  chan error
	sync chan struct{}
}

// Open opens or creates the log database and starts its writer.
func Open(o Options) (*Log, error) {
	l := &Log{
		now: o.Now, diskBytes: o.DiskBytes, log: o.Logger,
		ops: make(chan op, 8192), done: make(chan struct{}), ended: make(chan struct{}),
		dens: map[string]*denState{}, defaults: Defaults, waiters: map[string]chan struct{}{},
		diskPct: 100,
	}
	if l.now == nil {
		l.now = time.Now
	}
	if l.log == nil {
		l.log = slog.Default().With("component", "activity")
	}
	if l.diskBytes == nil {
		dir := filepath.Dir(o.Path)
		l.diskBytes = func() (uint64, uint64) { return hostinfo.DiskBytes(dir) }
	}
	if err := l.openDB(o.Path); err != nil {
		l.closeDB()
		return nil, err
	}
	l.checkDisk()
	l.wg.Add(1)
	go l.writer()
	every := o.PruneEvery
	if every == 0 {
		every = 10 * time.Minute
	}
	if every > 0 {
		l.wg.Add(1)
		go l.housekeeping(every)
	}
	return l, nil
}

// openDB opens the connections, updates the schema and loads the state.
func (l *Log) openDB(path string) error {
	for _, h := range []struct {
		db    **sql.DB
		conns int
	}{{&l.wdb, 1}, {&l.hdb, 1}, {&l.db, 4}} {
		db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
		if err != nil {
			return fmt.Errorf("open %s: %w", path, err)
		}
		db.SetMaxOpenConns(h.conns)
		*h.db = db
	}
	if _, err := l.wdb.Exec(schema); err != nil {
		return fmt.Errorf("init %s: %w", path, err)
	}
	if err := addColumns(l.wdb); err != nil {
		return fmt.Errorf("init %s: %w", path, err)
	}
	return l.load()
}

func (l *Log) closeDB() error {
	var errs []error
	for _, db := range []*sql.DB{l.db, l.hdb, l.wdb} {
		if db != nil {
			errs = append(errs, db.Close())
		}
	}
	return errors.Join(errs...)
}

// addColumns adds the columns of newer versions: events.fmt (compression, old rows are plain) and dens.link_seq.
func addColumns(db *sql.DB) error {
	for _, c := range []struct{ table, name string }{{"events", "fmt"}, {"dens", "link_seq"}} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, c.table, c.name).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE ` + c.table + ` ADD COLUMN ` + c.name + ` INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	return nil
}

// Close writes what is queued and closes the database.
func (l *Log) Close() error {
	if l.closing.Swap(true) {
		return nil
	}
	close(l.done)
	l.wg.Wait()
	return l.closeDB()
}

// load reads the state with the connection of the writer. Only Open and the writer call it, outside a transaction.
func (l *Log) load() error {
	var raw string
	err := l.wdb.QueryRow(`SELECT value FROM meta WHERE key = 'defaults'`).Scan(&raw)
	if err == nil {
		var d model.ActivitySettings
		if json.Unmarshal([]byte(raw), &d) == nil {
			l.defaults = normalize(d, Defaults)
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	rows, err := l.wdb.Query(`SELECT id, name, link_id, settings, seq, deleted_at, paused, link_seq FROM dens`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, settings string
		var deleted int64
		b := &denState{unswept: true}
		if err := rows.Scan(&id, &b.name, &b.link, &settings, &b.seq, &deleted, &b.paused, &b.linkSeq); err != nil {
			rows.Close()
			return err
		}
		_ = json.Unmarshal([]byte(settings), &b.settings)
		b.settings = normalize(b.settings, l.defaults)
		if deleted > 0 {
			b.deleted = time.UnixMilli(deleted).UTC()
		}
		for c := range numChains {
			b.chains[c] = chainState{anchorHash: genesis(id, c), headHash: genesis(id, c)}
		}
		l.dens[id] = b
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = l.wdb.Query(`SELECT den, chain, head_cseq, head_hash, anchor_cseq, anchor_hash, bytes, count FROM chains`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var c int
		var s chainState
		if err := rows.Scan(&id, &c, &s.headCseq, &s.headHash, &s.anchorCseq, &s.anchorHash, &s.bytes, &s.count); err != nil {
			return err
		}
		if b := l.dens[id]; b != nil && c >= 0 && c < numChains {
			b.chains[c] = s
		}
	}
	return rows.Err()
}

// genesis is the anchor of an empty chain.
func genesis(den string, chain int) string {
	h := sha256.Sum256([]byte("knoll-activity\x00" + den + "\x00" + chainNames[chain]))
	return hex.EncodeToString(h[:])
}

func chainHash(prev, body string) string {
	h := sha256.New()
	h.Write([]byte(prev))
	h.Write([]byte{'\n'})
	h.Write([]byte(body))
	return hex.EncodeToString(h.Sum(nil))
}

// normalize fills zero values from def and clamps the limits.
func normalize(s, def model.ActivitySettings) model.ActivitySettings {
	if s.Mode != model.ActivityDetailed {
		s.Mode = model.ActivityBasic
	}
	fill := func(v *int, d, max int) {
		if *v <= 0 {
			*v = d
		}
		if *v > max {
			*v = max
		}
	}
	fill(&s.BasicRetentionDays, def.BasicRetentionDays, 3650)
	fill(&s.BasicMaxMB, def.BasicMaxMB, 102400)
	fill(&s.DetailedRetentionDays, def.DetailedRetentionDays, 3650)
	fill(&s.DetailedMaxMB, def.DetailedMaxMB, 102400)
	return s
}

// apply sets the fields of req on s; it rejects bad values.
func apply(s model.ActivitySettings, req model.ActivitySettingsRequest) (model.ActivitySettings, error) {
	if req.Mode != nil {
		switch *req.Mode {
		case model.ActivityBasic, model.ActivityDetailed:
			s.Mode = *req.Mode
		default:
			return s, fmt.Errorf("mode must be basic or detailed")
		}
	}
	if req.ClipboardText != nil {
		s.ClipboardText = *req.ClipboardText
	}
	set := func(dst *int, v *int, name string, max int) error {
		if v == nil {
			return nil
		}
		if *v < 1 || *v > max {
			return fmt.Errorf("%s must be from 1 to %d", name, max)
		}
		*dst = *v
		return nil
	}
	if err := errors.Join(
		set(&s.BasicRetentionDays, req.BasicRetentionDays, "basic_retention_days", 3650),
		set(&s.BasicMaxMB, req.BasicMaxMB, "basic_max_mb", 102400),
		set(&s.DetailedRetentionDays, req.DetailedRetentionDays, "detailed_retention_days", 3650),
		set(&s.DetailedMaxMB, req.DetailedMaxMB, "detailed_max_mb", 102400),
	); err != nil {
		return s, err
	}
	return s, nil
}

// ---- reads of the in-memory state ----

// Known reports whether the log knows den id (also a deleted one).
func (l *Log) Known(id string) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.dens[id] != nil
}

// Scope returns the link and name of a den, also after its delete.
func (l *Log) Scope(id string) (link, name string, ok bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	b := l.dens[id]
	if b == nil {
		return "", "", false
	}
	return b.link, b.name, true
}

// LinkSeq is the seq of the last entry that the link of den id may not read (0: none, see SetLink).
func (l *Log) LinkSeq(id string) int64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if b := l.dens[id]; b != nil {
		return b.linkSeq
	}
	return 0
}

// SetLink moves the log of den id to another link. All entries stay. The callers of the new link read
// only the entries after the move: the older ones have names, addresses and input of other people.
func (l *Log) SetLink(id, link string) error {
	return l.do(func(tx *sql.Tx) error {
		l.mu.Lock()
		defer l.mu.Unlock()
		b := l.dens[id]
		if b == nil {
			return ErrUnknown
		}
		if _, err := tx.Exec(`UPDATE dens SET link_id = ?, link_seq = ? WHERE id = ?`, link, b.seq, id); err != nil {
			return err
		}
		b.link, b.linkSeq = link, b.seq
		return nil
	})
}

// Mode is the mode of den id ("" when unknown).
func (l *Log) Mode(id string) string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if b := l.dens[id]; b != nil {
		return b.settings.Mode
	}
	return ""
}

// Detailed reports whether detailed entries of den id are written now.
func (l *Log) Detailed(id string) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	b := l.dens[id]
	return b != nil && b.deleted.IsZero() && b.settings.Mode == model.ActivityDetailed && b.paused == ""
}

// ClipboardText reports whether clipboard text is stored for den id.
func (l *Log) ClipboardText(id string) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	b := l.dens[id]
	return b != nil && b.settings.ClipboardText
}

// Defaults are the node defaults for new dens.
func (l *Log) Defaults() model.ActivitySettings {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.defaults
}

// ---- writes ----

// Add queues e. The writer sets its seq, den-relative time and hash.
// Basic entries wait up to a second for room; detailed entries never wait.
func (l *Log) Add(e model.ActivityEvent) {
	if l.closing.Load() {
		return
	}
	if e.Time.IsZero() {
		e.Time = l.now()
	}
	e.Time = e.Time.UTC().Truncate(time.Millisecond)
	if e.Result == "" {
		e.Result = model.ActivityOK
	}
	o := op{ev: &e}
	if e.Detailed {
		select {
		case l.ops <- o:
		default:
			l.mu.Lock()
			if b := l.dens[e.Den]; b != nil {
				b.dropped++
			}
			l.mu.Unlock()
		}
		return
	}
	select {
	case l.ops <- o:
	case <-time.After(time.Second):
		l.log.Warn("activity queue is full; an entry is lost", "den", e.Den, "action", e.Action)
	}
}

// Flush waits until every queued entry is written.
func (l *Log) Flush() {
	if l.closing.Load() {
		return
	}
	ch := make(chan struct{})
	select {
	case l.ops <- op{sync: ch}:
	case <-l.ended:
		return
	}
	select {
	case <-ch:
	case <-l.ended:
	}
}

var errClosed = errors.New("activity log is closed")

// do runs fn in the writer, in one transaction, after the queued entries.
func (l *Log) do(fn func(tx *sql.Tx) error) error {
	if l.closing.Load() {
		return errClosed
	}
	res := make(chan error, 1)
	select {
	case l.ops <- op{fn: fn, res: res}:
	case <-l.ended:
		return errClosed
	}
	select {
	case err := <-res:
		return err
	case <-l.ended:
	}
	select {
	case err := <-res: // the last work of the writer
		return err
	default:
		return errClosed
	}
}

func (l *Log) writer() {
	defer l.wg.Done()
	defer close(l.ended)
	batch := make([]op, 0, 256)
	for {
		select {
		case o := <-l.ops:
			batch = append(batch[:0], o)
		drain:
			for len(batch) < cap(batch) {
				select {
				case o := <-l.ops:
					batch = append(batch, o)
				default:
					break drain
				}
			}
			l.run(batch)
		case <-l.done:
			for {
				select {
				case o := <-l.ops:
					l.run([]op{o})
				default:
					return
				}
			}
		}
	}
}

// run writes a batch: entries in one transaction, then each function in its own.
func (l *Log) run(batch []op) {
	var evs []*model.ActivityEvent
	flush := func() {
		if len(evs) > 0 {
			l.write(evs)
			evs = evs[:0]
		}
	}
	for _, o := range batch {
		switch {
		case o.ev != nil:
			evs = append(evs, o.ev)
		case o.fn != nil:
			flush()
			o.res <- l.tx(o.fn)
		case o.sync != nil:
			flush()
			close(o.sync)
		}
	}
	flush()
}

func (l *Log) tx(fn func(tx *sql.Tx) error) error {
	tx, err := l.wdb.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		l.reload()
		return err
	}
	if err := tx.Commit(); err != nil {
		l.reload()
		return err
	}
	return nil
}

// reload reads the state again after a failed transaction.
func (l *Log) reload() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dens = map[string]*denState{}
	if err := l.load(); err != nil {
		l.log.Error("cannot read the activity log state", "err", err)
	}
}

// write appends entries in one transaction and wakes the followers.
func (l *Log) write(evs []*model.ActivityEvent) {
	var touched map[string]bool
	err := l.tx(func(tx *sql.Tx) (err error) {
		touched, err = l.insert(tx, evs)
		return err
	})
	if err != nil {
		l.log.Warn("cannot write activity entries", "count", len(evs), "err", err)
		return
	}
	l.wake(touched)
	l.checkCaps(touched)
}

// insert appends entries and saves the state of their dens. The caller holds the writer.
func (l *Log) insert(tx *sql.Tx, evs []*model.ActivityEvent) (touched map[string]bool, err error) {
	ins, err := tx.Prepare(`INSERT INTO events (den, seq, chain, cseq, ts, grp, action, actor, session, body, size, hash, fmt) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return nil, err
	}
	defer ins.Close()
	touched = map[string]bool{}
	for _, e := range evs {
		if err := l.append(tx, ins, e); err != nil {
			return nil, err
		}
		touched[e.Den] = true
	}
	return touched, l.saveHeads(tx, touched)
}

// append writes one entry. The caller holds the writer.
func (l *Log) append(tx *sql.Tx, ins *sql.Stmt, e *model.ActivityEvent) error {
	l.mu.Lock()
	b := l.dens[e.Den]
	if b == nil || (e.Detailed && (b.settings.Mode != model.ActivityDetailed || b.paused != "")) {
		l.mu.Unlock()
		return nil
	}
	chain := chainBasic
	switch {
	case e.Detailed:
		chain = chainDetailed
	case e.Group == model.ActivityGroupLog:
		chain = chainLog
	}
	b.seq++
	e.Seq = b.seq
	cs := &b.chains[chain]
	prev := cs.headHash
	cseq := cs.headCseq + 1
	l.mu.Unlock()

	e.Hash = ""
	if e.Actor.Label == "" {
		e.Actor.Label = Label(e.Actor)
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	hash := chainHash(prev, string(raw))
	stored, format := encodeBody(raw)
	size := int64(len(stored) + len(hash) + rowOverhead)
	actor := strings.ToLower(e.Actor.Label + " " + e.Actor.Email + " " + e.Actor.ID + " " + e.Actor.Agent)
	if _, err := ins.Exec(e.Den, e.Seq, chain, cseq, e.Time.UnixMilli(), e.Group, e.Action, actor, e.Session, stored, size, hash, format); err != nil {
		return err
	}
	e.Hash = hash
	l.mu.Lock()
	cs.headCseq, cs.headHash = cseq, hash
	cs.bytes += size
	cs.count++
	l.mu.Unlock()
	return nil
}

// saveHeads stores the chain heads and seq of the dens in ids.
func (l *Log) saveHeads(tx *sql.Tx, ids map[string]bool) error {
	for id := range ids {
		l.mu.RLock()
		b := l.dens[id]
		seq := b.seq
		chains := b.chains
		l.mu.RUnlock()
		if _, err := tx.Exec(`UPDATE dens SET seq = ? WHERE id = ?`, seq, id); err != nil {
			return err
		}
		for c, s := range chains {
			if _, err := tx.Exec(`INSERT INTO chains (den, chain, head_cseq, head_hash, anchor_cseq, anchor_hash, bytes, count)
				VALUES (?,?,?,?,?,?,?,?) ON CONFLICT (den, chain) DO UPDATE SET head_cseq = excluded.head_cseq,
				head_hash = excluded.head_hash, anchor_cseq = excluded.anchor_cseq, anchor_hash = excluded.anchor_hash,
				bytes = excluded.bytes, count = excluded.count`,
				id, c, s.headCseq, s.headHash, s.anchorCseq, s.anchorHash, s.bytes, s.count); err != nil {
				return err
			}
		}
	}
	return nil
}

func (l *Log) wake(ids map[string]bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id := range ids {
		if ch := l.waiters[id]; ch != nil {
			close(ch)
			delete(l.waiters, id)
		}
	}
}

// Wait blocks until den id has an entry newer than after, ctx ends or d passes.
func (l *Log) Wait(ctx context.Context, id string, after int64, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		l.mu.Lock()
		b := l.dens[id]
		if b == nil || b.seq > after {
			l.mu.Unlock()
			return
		}
		ch := l.waiters[id]
		if ch == nil {
			ch = make(chan struct{})
			l.waiters[id] = ch
		}
		l.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return
		case <-t.C:
			return
		case <-l.done:
			return
		}
	}
}

// Register makes the log of a new or existing den. A den that the
// log knows keeps its settings; s (nil: the node defaults) sets a new one.
func (l *Log) Register(id, name, link string, s *model.ActivitySettings) error {
	l.mu.RLock()
	b := l.dens[id]
	l.mu.RUnlock()
	if b != nil && b.deleted.IsZero() {
		if b.name == name {
			return nil
		}
		return l.do(func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE dens SET name = ? WHERE id = ?`, name, id)
			if err == nil {
				l.mu.Lock()
				b.name = name
				l.mu.Unlock()
			}
			return err
		})
	}
	settings := l.Defaults()
	if s != nil {
		settings = normalize(*s, settings)
	}
	raw, _ := json.Marshal(settings)
	return l.do(func(tx *sql.Tx) error {
		if b != nil {
			// A den id came back (adoption): start a fresh log.
			if err := deleteDenRows(tx, id); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO dens (id, name, link_id, settings) VALUES (?,?,?,?)`, id, name, link, string(raw)); err != nil {
			return err
		}
		nb := &denState{name: name, link: link, settings: settings}
		for c := range numChains {
			g := genesis(id, c)
			nb.chains[c] = chainState{anchorHash: g, headHash: g}
		}
		l.mu.Lock()
		l.dens[id] = nb
		l.mu.Unlock()
		return nil
	})
}

func deleteDenRows(tx *sql.Tx, id string) error {
	for _, q := range []string{`DELETE FROM events WHERE den = ?`, `DELETE FROM chains WHERE den = ?`, `DELETE FROM dens WHERE id = ?`} {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	return nil
}

// MarkDeleted keeps the log of a deleted den for DeletedKeep.
func (l *Log) MarkDeleted(id string) {
	now := l.now().UTC()
	err := l.do(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE dens SET deleted_at = ? WHERE id = ?`, now.UnixMilli(), id); err != nil {
			return err
		}
		l.mu.Lock()
		if b := l.dens[id]; b != nil {
			b.deleted = now
		}
		l.mu.Unlock()
		return nil
	})
	if err != nil {
		l.log.Warn("cannot mark the activity log of a deleted den", "den", id, "err", err)
	}
}

// Deleted reports whether the den of a log is deleted (MarkDeleted).
func (l *Log) Deleted(id string) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	b := l.dens[id]
	return b != nil && !b.deleted.IsZero()
}

// Restore takes back MarkDeleted for a den that is there again. The entries and the settings stay.
func (l *Log) Restore(id string) {
	if !l.Deleted(id) {
		return
	}
	err := l.do(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE dens SET deleted_at = 0 WHERE id = ?`, id); err != nil {
			return err
		}
		l.mu.Lock()
		if b := l.dens[id]; b != nil {
			b.deleted = time.Time{}
		}
		l.mu.Unlock()
		return nil
	})
	if err != nil {
		l.log.Warn("cannot use the activity log of a den again", "den", id, "err", err)
	}
}

// SetDefaults changes the node defaults.
func (l *Log) SetDefaults(req model.ActivitySettingsRequest) (model.ActivitySettings, error) {
	d, err := apply(l.Defaults(), req)
	if err != nil {
		return d, &BadRequest{err.Error()}
	}
	raw, _ := json.Marshal(d)
	err = l.do(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('defaults', ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, string(raw))
		return err
	})
	if err != nil {
		return d, err
	}
	l.mu.Lock()
	l.defaults = d
	l.mu.Unlock()
	return d, nil
}

// BadRequest is an invalid value of a caller.
type BadRequest struct{ Msg string }

func (e *BadRequest) Error() string { return e.Msg }

// SetSettings changes the settings of den id and logs the change as c.
func (l *Log) SetSettings(id string, req model.ActivitySettingsRequest, c Caller) (model.ActivityStatus, error) {
	var old, s model.ActivitySettings
	var refused error // not an error of the transaction, which would read the state of all dens again
	err := l.do(func(tx *sql.Tx) (err error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		b := l.dens[id]
		if b == nil {
			refused = ErrUnknown
			return nil
		}
		old = b.settings
		if s, err = apply(old, req); err != nil {
			refused = &BadRequest{err.Error()}
			return nil
		}
		raw, _ := json.Marshal(s)
		if _, err := tx.Exec(`UPDATE dens SET settings = ? WHERE id = ?`, string(raw), id); err != nil {
			return err
		}
		b.settings = s
		return nil
	})
	if err = cmp.Or(refused, err); err != nil {
		return model.ActivityStatus{}, err
	}
	if s.Mode != old.Mode {
		text := "Turned on detailed activity logging"
		if s.Mode == model.ActivityBasic {
			text = "Turned off detailed activity logging"
		}
		l.Add(l.event(id, c, "activity.mode", text, map[string]any{"from": old.Mode, "to": s.Mode, "clipboard_text": s.ClipboardText}))
	}
	if changed := settingChanges(old, s); len(changed) > 0 {
		l.Add(l.event(id, c, "activity.settings", "Changed the activity log settings", changed))
	}
	l.Flush()
	l.applyCaps(map[string]bool{id: true})
	return l.Status(id)
}

func settingChanges(a, b model.ActivitySettings) map[string]any {
	out := map[string]any{}
	add := func(name string, x, y any) {
		if x != y {
			out[name] = map[string]any{"from": x, "to": y}
		}
	}
	add("clipboard_text", a.ClipboardText, b.ClipboardText)
	add("basic_retention_days", a.BasicRetentionDays, b.BasicRetentionDays)
	add("basic_max_mb", a.BasicMaxMB, b.BasicMaxMB)
	add("detailed_retention_days", a.DetailedRetentionDays, b.DetailedRetentionDays)
	add("detailed_max_mb", a.DetailedMaxMB, b.DetailedMaxMB)
	if a.Mode != b.Mode {
		delete(out, "clipboard_text")
	}
	return out
}

// event builds a log-group entry of the log itself.
func (l *Log) event(id string, c Caller, action, text string, details map[string]any) model.ActivityEvent {
	return model.ActivityEvent{
		Den: id, Group: model.ActivityGroupLog, Action: action, Actor: c.Actor, Via: c.Via, Relay: c.Relay,
		IP: c.IP, RequestID: c.RequestID, Text: text, Details: details, Result: model.ActivityOK,
	}
}

// Status describes the log of den id.
func (l *Log) Status(id string) (model.ActivityStatus, error) {
	l.mu.RLock()
	b := l.dens[id]
	if b == nil {
		l.mu.RUnlock()
		return model.ActivityStatus{}, ErrUnknown
	}
	st := model.ActivityStatus{
		Den: id, Settings: b.settings, Defaults: l.defaults, Paused: b.paused,
		BasicBytes:    b.chains[chainBasic].bytes + b.chains[chainLog].bytes,
		DetailedBytes: b.chains[chainDetailed].bytes,
		Events:        b.chains[chainBasic].count + b.chains[chainDetailed].count + b.chains[chainLog].count,
		Latest:        b.seq, DiskFreePct: l.diskPct, Estimate: Estimate,
	}
	st.Capturing = b.settings.Mode == model.ActivityDetailed && b.paused == "" && b.deleted.IsZero()
	st.PausedMessage = pausedMessage(b.paused, b.settings)
	if !b.deleted.IsZero() {
		t := b.deleted
		st.DeletedAt = &t
	}
	l.mu.RUnlock()
	var ts sql.NullInt64
	var head sql.NullString
	if err := l.db.QueryRow(`SELECT MIN(ts) FROM events WHERE den = ?`, id).Scan(&ts); err != nil {
		return st, err
	}
	if ts.Valid {
		t := time.UnixMilli(ts.Int64).UTC()
		st.Oldest = &t
	}
	if err := l.db.QueryRow(`SELECT hash FROM events WHERE den = ? ORDER BY seq DESC LIMIT 1`, id).Scan(&head); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return st, err
	}
	st.Head = head.String
	return st, nil
}

func pausedMessage(reason string, s model.ActivitySettings) string {
	switch reason {
	case model.ActivityPausedDisk:
		return fmt.Sprintf("Detailed logging is paused: the node disk has less than %.0f %% free. It starts again when there is more free space.", diskLowPct)
	case model.ActivityPausedCap:
		return fmt.Sprintf("Detailed logging is paused: the detailed entries reached the cap of %d MB. It starts again when retention removes old entries, or when you increase the cap.", s.DetailedMaxMB)
	}
	return ""
}
