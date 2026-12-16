package activity

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"strings"
	"testing"

	"modernc.org/sqlite"

	"github.com/mburakdonmez/knoll/internal/model"
)

// knoll_test_pack(text) is the fmtZstd2 form of text, so a test can edit a compressed row in SQL.
func init() {
	sqlite.MustRegisterDeterministicScalarFunction("knoll_test_pack", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		c, err := codec()
		if err != nil {
			return nil, err
		}
		s, _ := args[0].(string)
		return c.enc.EncodeAll([]byte(s), nil), nil
	})
}

// noise is n characters of random text that zstd cannot make much smaller.
func noise(n int) string {
	b := make([]byte, n*3/4+1)
	_, _ = rand.Read(b)
	return base64.RawStdEncoding.EncodeToString(b)[:n]
}

func TestCodecRoundTrip(t *testing.T) {
	bodies := []string{
		`{"den":"0123456789ab","seq":1,"time":"2026-11-02T10:00:00Z","group":"commands","action":"exec.run","actor":{"kind":"user","label":"ana@example.com"},"text":"Ran: ls -la"}`,
		`{"den":"0123456789ab","seq":2,"action":"terminal.input","details":{"lines":[{"t":12,"text":"şifre: ünlü ✓ 日本"}]}}`,
		`{"den":"0123456789ab","seq":3,"action":"display.input","details":{"events":[` + strings.Repeat(`{"t":33,"type":"move","x":640,"y":360},`, 200) + `{"t":1}]}}`,
	}
	for _, b := range bodies {
		stored, format := encodeBody([]byte(b))
		if format != fmtZstd2 || len(stored) >= len(b) {
			t.Fatalf("format %d, %d → %d bytes", format, len(b), len(stored))
		}
		plain, err := decodeBody(int64(format), stored)
		if err != nil || string(plain) != b {
			t.Fatalf("round trip: %v %q", err, plain)
		}
	}
	// Bytes that zstd cannot make smaller stay plain.
	if stored, format := encodeBody([]byte("{}")); format != fmtPlain || string(stored) != "{}" {
		t.Fatalf("tiny body: format %d %q", format, stored)
	}
	if _, err := decodeBody(7, []byte("x")); err == nil || !strings.Contains(err.Error(), "unknown format 7") {
		t.Fatalf("unknown format: %v", err)
	}
}

// oldSchema is the events table of Knoll before compression: no fmt column.
const oldSchema = `CREATE TABLE events (
	den TEXT NOT NULL, seq INTEGER NOT NULL, chain INTEGER NOT NULL, cseq INTEGER NOT NULL, ts INTEGER NOT NULL,
	grp TEXT NOT NULL, action TEXT NOT NULL, actor TEXT NOT NULL, session TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL, size INTEGER NOT NULL, hash TEXT NOT NULL, PRIMARY KEY (den, seq)
) WITHOUT ROWID`

// A log of an older Knoll (plain rows, no fmt column) opens, reads and
// verifies; new rows are compressed, and the mixed log reads and verifies.
func TestOldPlainRowsAndNewCompressedRows(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", &model.ActivitySettings{Mode: model.ActivityDetailed})
	f.add(den, "exec.run", false)
	f.add(den, "terminal.input", true)
	f.add(den, "file.upload", false)
	f.l.Close()
	// Rewrite the table as an older Knoll wrote it.
	f.exec(`CREATE TABLE plain AS SELECT den, seq, chain, cseq, ts, grp, action, actor, session,
		knoll_activity_body(fmt, body) AS body, size, hash FROM events`)
	f.exec(`DROP TABLE events`)
	f.exec(oldSchema)
	f.exec(`INSERT INTO events SELECT * FROM plain`)
	f.exec(`DROP TABLE plain`)
	f.open()
	if v := f.verify(den); !v.OK || v.Checked != 3 {
		t.Fatalf("old rows: %+v", v)
	}
	f.add(den, "exec.run", false)
	f.add(den, "terminal.input", true)
	p := f.page(den, Query{Detailed: true})
	if len(p.Events) != 5 || p.Events[0].Action != "terminal.input" || p.Events[4].Action != "exec.run" {
		t.Fatalf("mixed page %+v", p.Events)
	}
	if got := f.page(den, Query{Text: "FILE.UPLOAD"}); len(got.Events) != 1 {
		t.Fatalf("search over a plain row: %+v", got.Events)
	}
	if got := f.page(den, Query{Text: "exec.run"}); len(got.Events) != 2 {
		t.Fatalf("search over plain and compressed rows: %+v", got.Events)
	}
	if v := f.verify(den); !v.OK || v.Checked != 5 {
		t.Fatalf("mixed rows: %+v", v)
	}
	var plain, zstd int
	f.query(`SELECT SUM(fmt = 0), SUM(fmt = 2) FROM events`, &plain, &zstd)
	if plain != 3 || zstd != 2 {
		t.Fatalf("formats: %d plain, %d zstd", plain, zstd)
	}
	var buf bytes.Buffer
	if err := f.l.Export(context.Background(), den, Query{Detailed: true}, "jsonl", &buf); err != nil || strings.Count(buf.String(), "\n") != 5 {
		t.Fatalf("export: %v %q", err, buf.String())
	}
}

// A damaged compressed row gives a clear error on read and export, and Verify names it.
func TestDamagedCompressedRow(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	for range 3 {
		f.add(den, "exec.run", false)
	}
	f.l.Flush()
	f.l.Close()
	var stored []byte
	f.query(`SELECT body FROM events WHERE seq = 2 AND fmt = 2`, &stored)
	stored[len(stored)/2] ^= 0xff
	f.exec(`UPDATE events SET body = ? WHERE seq = 2`, stored)
	f.open()
	_, err := f.l.Query(context.Background(), den, Query{})
	if err == nil || !strings.Contains(err.Error(), "activity entry 2: the compressed entry is damaged") {
		t.Fatalf("query: %v", err)
	}
	if err := f.l.Export(context.Background(), den, Query{}, "csv", &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "entry 2") {
		t.Fatalf("export: %v", err)
	}
	if v := f.verify(den); v.OK || v.BrokenAt != 2 || !strings.Contains(v.Problem, "entry 2 cannot be read: the compressed entry is damaged") {
		t.Fatalf("verify: %+v", v)
	}
}

func (f *fixture) query(q string, dest ...any) {
	f.t.Helper()
	db, err := sql.Open("sqlite", "file:"+f.path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(q).Scan(dest...); err != nil {
		f.t.Fatal(err)
	}
}
