package relay

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/totp"
)

// testSeed is "12345678901234567890" (the RFC 6238 SHA1 seed) in base32.
const testSeed = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

func testKey(t *testing.T, uri string) totp.Key {
	t.Helper()
	k, err := totp.Parse(uri)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func (st *secretsTeam) otp(token, name string) (model.SecretOTP, model.ErrorBody, int) {
	st.t.Helper()
	var out model.SecretOTP
	var eb model.ErrorBody
	code, raw := st.rawCall("POST", st.path("/secrets/"+name+"/otp"), token, "{}")
	if code == 200 {
		json.Unmarshal([]byte(raw), &out)
	} else {
		json.Unmarshal([]byte(raw), &eb)
	}
	return out, eb, code
}

func (st *secretsTeam) rawCall(method, path, token, body string) (int, string) {
	st.t.Helper()
	r, _ := http.NewRequest(method, st.srv.URL+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		st.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestTOTPSecretCreateAndShowCode(t *testing.T) {
	st := newSecretsTeam(t, Config{})
	st.values = append(st.values, testSeed)
	o := st.owner.Token
	uri := "otpauth://totp/ACME%20Co:jane@example.com?secret=" + strings.ToLower(testSeed) + "&issuer=ACME%20Co&digits=8&algorithm=SHA256"
	s := st.create(o, st.team.ID, model.SecretCreateRequest{Name: "acme", Kind: model.SecretKindTOTP, Value: uri})
	want := model.TOTPInfo{Issuer: "ACME Co", Account: "jane@example.com", Algorithm: "SHA256", Digits: 8, Period: 30}
	if s.Kind != model.SecretKindTOTP || s.TOTP == nil || *s.TOTP != want {
		t.Fatalf("created %+v %+v", s, s.TOTP)
	}
	st.create(o, st.team.ID, model.SecretCreateRequest{Name: "seed", Kind: model.SecretKindTOTP, Value: "gezd gnbv gy3t qojq gezd gnbv gy3t qojq"})
	st.create(o, st.team.ID, model.SecretCreateRequest{Name: "plain", Value: st.value("plain")})

	// The list shows the kind and the public part, never the seed.
	var list []model.Secret
	_, raw := st.rawCall("GET", st.path("/secrets"), st.mem.Token, "")
	if strings.Contains(raw, testSeed) || strings.Contains(strings.ToUpper(raw), testSeed) {
		t.Fatal("the list has the seed")
	}
	st.call("GET", st.path("/secrets"), st.mem.Token, nil, &list)
	kinds := map[string]string{}
	for _, s := range list {
		kinds[s.Name] = s.Kind
	}
	if kinds["acme"] != "totp" || kinds["seed"] != "totp" || kinds["plain"] != "plain" {
		t.Fatalf("kinds %v", kinds)
	}

	// Reveal (read) gives the normalized URI.
	v, code := st.reveal(o, st.team.ID, "seed", 0)
	if code != 200 || v.Value != "otpauth://totp/?secret="+testSeed+"&algorithm=SHA1&digits=6&period=30" {
		t.Fatalf("reveal = %d %q", code, v.Value)
	}

	// Show code needs use, not read: a member gets it.
	out, eb, code := st.otp(st.mem.Token, "acme")
	k := testKey(t, uri)
	wantCode, exp := k.Code(st.clock.now())
	if code != 200 || out.Code != wantCode || len(out.Code) != 8 || out.ExpiresIn != 30 || !out.ExpiresAt.Equal(exp) || out.Waited || out.Period != 30 || out.Digits != 8 {
		t.Fatalf("otp = %d %+v %q", code, out, eb.Error.Message)
	}
	if _, code := st.reveal(st.mem.Token, st.team.ID, "acme", 0); code != 403 {
		t.Fatalf("member reveal = %d, want 403", code)
	}
	st.rule(o, model.RuleRequest{Subject: "group:" + st.opsGroup, Resource: "secret:acme", Effect: "deny", Actions: []string{"use"}})
	st.rule(o, model.RuleRequest{Subject: "user:" + st.denied.User.ID, Resource: "secret:*", Effect: "deny", Actions: []string{"list", "use"}})
	for _, c := range []struct {
		name, token, secret string
		code                int
		msg                 string
	}{
		{"no use", st.ops.Token, "acme", 403, "you may not use"},
		{"viewer", st.viewer.Token, "acme", 404, "no such secret"},
		{"deny list", st.denied.Token, "acme", 404, "no such secret"},
		{"plain secret", st.mem.Token, "plain", 409, "not a TOTP secret"},
		{"missing", st.mem.Token, "nope", 404, "no such secret"},
	} {
		if _, eb, code := st.otp(c.token, c.secret); code != c.code || !strings.Contains(eb.Error.Message, c.msg) {
			t.Errorf("%s = %d %q", c.name, code, eb.Error.Message)
		}
	}

	// The audit has otp_show, never the code.
	es := st.audit(o, st.team.ID)
	i := slices.IndexFunc(es, func(e model.SecretAuditEntry) bool { return e.Action == model.AuditOTPShow })
	if i < 0 || es[i].Secret != "acme" || es[i].User == nil || es[i].User.ID != st.mem.User.ID || es[i].Version != 1 || countAudit(es, "acme", model.AuditOTPShow) != 1 {
		t.Fatalf("otp_show audit %+v", es)
	}
	if i := slices.IndexFunc(es, func(e model.SecretAuditEntry) bool { return e.Secret == "acme" && e.Action == model.AuditCreate }); i < 0 || es[i].Detail != "totp" {
		t.Fatal("create audit without totp")
	}
	for _, e := range es {
		if strings.Contains(e.Detail, wantCode) {
			t.Fatal("an audit entry has the code")
		}
	}
	if strings.Contains(st.log.String(), wantCode) {
		t.Fatal("the log has the code")
	}
}

func TestTOTPWaitRule(t *testing.T) {
	st := newSecretsTeam(t, Config{})
	st.values = append(st.values, testSeed)
	st.create(st.owner.Token, st.team.ID, model.SecretCreateRequest{Name: "w", Kind: model.SecretKindTOTP, Value: testSeed})
	k := testKey(t, testSeed)
	// 2 s are left: the relay waits for the next period.
	st.clock.add(28 * time.Second)
	start := st.clock.now()
	out, _, code := st.otp(st.mem.Token, "w")
	next, exp := k.Code(start.Add(2 * time.Second))
	old, _ := k.Code(start)
	if code != 200 || !out.Waited || out.Code != next || out.Code == old || !out.ExpiresAt.Equal(exp) || out.ExpiresIn != 30 {
		t.Fatalf("wait = %d %+v", code, out)
	}
	if st.clock.now().Sub(start) != 2*time.Second {
		t.Fatalf("waited %v", st.clock.now().Sub(start))
	}
	// 3 s are left: no wait.
	st.clock.add(27 * time.Second)
	start = st.clock.now()
	out, _, _ = st.otp(st.mem.Token, "w")
	if c, _ := k.Code(start); out.Waited || out.Code != c || out.ExpiresIn != 3 || st.clock.now() != start {
		t.Fatalf("no wait = %+v", out)
	}
}

func TestTOTPSecretCreateErrors(t *testing.T) {
	st := newSecretsTeam(t, Config{})
	o := st.owner.Token
	for _, c := range []struct {
		in  model.SecretCreateRequest
		msg string
	}{
		{model.SecretCreateRequest{Name: "a", Kind: "hotp", Value: testSeed}, "kind must be plain or totp"},
		{model.SecretCreateRequest{Name: "a", Kind: "totp", Value: "not base32!"}, "not valid base32"},
		{model.SecretCreateRequest{Name: "a", Kind: "totp", Value: "otpauth://totp/x?secret=" + testSeed + "&digits=7"}, "digits must be 6 or 8"},
		{model.SecretCreateRequest{Name: "a", Kind: "totp", Value: "otpauth://totp/x?secret=" + testSeed + "&algorithm=MD5"}, "algorithm"},
		{model.SecretCreateRequest{Name: "a", Kind: "totp", Value: "otpauth://totp/x?secret=" + testSeed + "&period=0"}, "period"},
		{model.SecretCreateRequest{Name: "a", Kind: "totp", Value: "otpauth://totp/x?issuer=y"}, "no secret"},
		{model.SecretCreateRequest{Name: "a", Kind: "totp", Encoding: model.EncodingBase64, Value: "AP8="}, "is text"},
	} {
		var eb model.ErrorBody
		if code := st.call("POST", st.path("/secrets"), o, c.in, &eb); code != 400 || !strings.Contains(eb.Error.Message, c.msg) || strings.Contains(eb.Error.Message, testSeed) {
			t.Errorf("%+v = %d %q", c.in, code, eb.Error.Message)
		}
	}

	// A new version can change the kind; empty keeps it; a kind needs a value.
	st.create(o, st.team.ID, model.SecretCreateRequest{Name: "k", Value: st.value("k")})
	var s model.Secret
	seed := testSeed
	if code := st.call("PATCH", st.path("/secrets/k"), o, model.SecretUpdateRequest{Value: &seed, Kind: model.SecretKindTOTP}, &s); code != 200 || s.Kind != "totp" || s.Version != 2 {
		t.Fatalf("to totp = %d %+v", code, s)
	}
	bad := "nope!"
	var eb model.ErrorBody
	if code := st.call("PATCH", st.path("/secrets/k"), o, model.SecretUpdateRequest{Value: &bad}, &eb); code != 400 || !strings.Contains(eb.Error.Message, "base32") {
		t.Fatalf("empty kind keeps totp: %d %q", code, eb.Error.Message)
	}
	kind := model.SecretKindPlain
	if code := st.call("PATCH", st.path("/secrets/k"), o, model.SecretUpdateRequest{Kind: kind}, &eb); code != 400 || !strings.Contains(eb.Error.Message, "new value") {
		t.Fatalf("kind without value = %d %q", code, eb.Error.Message)
	}
	plain := st.value("k2")
	s = model.Secret{}
	if code := st.call("PATCH", st.path("/secrets/k"), o, model.SecretUpdateRequest{Value: &plain, Kind: kind}, &s); code != 200 || s.Kind != "plain" || s.TOTP != nil {
		t.Fatalf("to plain = %d %+v", code, s)
	}
	// A restore copies the kind of the old version.
	if code := st.call("POST", st.path("/secrets/k/versions/2/restore"), o, nil, &s); code != 200 || s.Kind != "totp" || s.Version != 4 || s.TOTP == nil {
		t.Fatalf("restore = %d %+v", code, s)
	}
	var vs []model.SecretVersion
	st.call("GET", st.path("/secrets/k/versions"), o, nil, &vs)
	if len(vs) != 4 || vs[0].Kind != "totp" || vs[1].Kind != "plain" || vs[2].Kind != "totp" || vs[3].Kind != "plain" {
		t.Fatalf("versions %+v", vs)
	}
	es := st.audit(o, st.team.ID)
	var details []string
	for _, e := range es {
		if e.Secret == "k" && (e.Action == model.AuditVersion || e.Action == model.AuditRestore) {
			details = append(details, e.Detail)
		}
	}
	if strings.Join(details, "|") != "from version 2, totp|plain|totp" {
		t.Fatalf("details %q", details)
	}
}

func TestTOTPUseInDen(t *testing.T) {
	st := newSecretsTeam(t, Config{})
	st.values = append(st.values, testSeed)
	o := st.owner.Token
	st.create(o, st.team.ID, model.SecretCreateRequest{Name: "gh", Kind: model.SecretKindTOTP, Value: testSeed})
	plainVal := st.value("db")
	st.create(o, st.team.ID, model.SecretCreateRequest{Name: "db", Value: plainVal})
	n1, _ := st.onlineUseNode("n1", model.NodeFeatures())
	var b model.Den
	if code := st.call("POST", "/api/v1/nodes/n1/api/v1/dens", st.mem.Token, model.CreateDenRequest{Kind: model.KindShell}, &b); code != 201 {
		t.Fatalf("create = %d", code)
	}
	usePath := "/api/v1/nodes/n1/api/v1/dens/" + b.ID + "/secrets/use"
	k := testKey(t, testSeed)
	code, _ := k.Code(st.clock.now())
	uri := "otpauth://totp/?secret=" + testSeed + "&algorithm=SHA1&digits=6&period=30"
	for i, c := range []struct {
		in          model.SecretUseRequest
		value, kind string
		expires     int
		detail      string
	}{
		{model.SecretUseRequest{Secret: "gh", Action: model.SecretUseClipboard, ClearAfterSec: 30}, code, "otp", 30, "otp"},
		{model.SecretUseRequest{Secret: "gh", Action: model.SecretUseType, Value: "otp"}, code, "otp", 30, "otp"},
		{model.SecretUseRequest{Secret: "gh", Action: model.SecretUseFile, Value: "otp"}, code, "otp", 30, "/tmp/knoll-secret-gh, otp"},
		{model.SecretUseRequest{Secret: "gh", Action: model.SecretUseFile, Value: "secret"}, uri, "secret", 0, "/tmp/knoll-secret-gh, secret"},
		{model.SecretUseRequest{Secret: "gh", Action: model.SecretUseClipboard, Value: "secret"}, uri, "secret", 0, "secret"},
		// A plain secret ignores value.
		{model.SecretUseRequest{Secret: "db", Action: model.SecretUseClipboard, Value: "otp"}, plainVal, "", 0, ""},
		{model.SecretUseRequest{Secret: "db", Action: model.SecretUseType, Value: "secret"}, plainVal, "", 0, ""},
	} {
		var eb model.ErrorBody
		if status := st.call("POST", usePath, st.mem.Token, c.in, &eb); status != 200 {
			t.Fatalf("%d: use %+v = %d %q", i, c.in, status, eb.Error.Message)
		}
		n1.mu.Lock()
		got, res := n1.values[len(n1.values)-1], n1.resolved[len(n1.resolved)-1]
		n1.mu.Unlock()
		if got != c.value || res.Kind != c.kind || res.ExpiresIn != c.expires {
			t.Fatalf("%d: node got %q %+v", i, got, res)
		}
		es := st.audit(o, st.team.ID)
		if e := es[0]; e.Secret != c.in.Secret || e.Detail != c.detail || strings.Contains(e.Detail, code) {
			t.Fatalf("%d: audit %+v", i, e)
		}
	}
	var eb model.ErrorBody
	if status := st.call("POST", usePath, st.mem.Token, model.SecretUseRequest{Secret: "gh", Action: model.SecretUseType, Value: "seed"}, &eb); status != 400 || !strings.Contains(eb.Error.Message, "value must be otp or secret") {
		t.Fatalf("bad value = %d %q", status, eb.Error.Message)
	}
	// An attach gives the den the seed (the URI), not a code.
	if n := len(n1.values); n != 7 {
		t.Fatalf("node calls %d", n)
	}
}

func TestClockCheck(t *testing.T) {
	var offset time.Duration
	var fail error
	var tr *testRelay
	tr = newTestRelay(t, Config{ClockSource: func(context.Context) (string, time.Time, error) {
		if fail != nil {
			return "example.test", time.Time{}, fail
		}
		return "example.test", tr.clock.now().Add(-offset).Truncate(time.Second), nil
	}})
	check := func() model.ClockCheck { return tr.rl.checkClock(context.Background()) }
	if c := check(); !c.OK || c.Source != "example.test" || c.OffsetMS != -500 || c.Error != "" {
		t.Fatalf("in sync: %+v", c)
	}
	offset = 10 * time.Second
	if c := check(); c.OK || c.OffsetMS != 9500 {
		t.Fatalf("10 s fast: %+v", c)
	}
	offset = -7 * time.Second
	if c := check(); c.OK || c.OffsetMS != -7500 {
		t.Fatalf("7 s slow: %+v", c)
	}
	fail = errors.New("no route to host")
	if c := check(); c.OK || c.Error == "" {
		t.Fatalf("failed: %+v", c)
	}

	// The status starts a check in the background and shows its result.
	fail, offset = nil, 10*time.Second
	tr.rl.clockStatus()
	deadline := time.Now().Add(5 * time.Second)
	var c *model.ClockCheck
	for c == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		c = tr.rl.clockStatus()
	}
	if c == nil || c.OK || c.OffsetMS != 9500 {
		t.Fatalf("status %+v", c)
	}
	// A recent check is not done again.
	offset = 0
	if c := tr.rl.clockStatus(); c.OffsetMS != 9500 {
		t.Fatalf("checked again: %+v", c)
	}
	tr.clock.add(clockEvery)
	tr.rl.clockStatus()
	tr.rl.wg.Wait()
	if c := tr.rl.clockStatus(); !c.OK {
		t.Fatalf("after 6 h: %+v", c)
	}
}
