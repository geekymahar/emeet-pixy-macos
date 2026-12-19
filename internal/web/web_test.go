package web

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/geekymahar/emeet-pixy-macos/internal/config"
	"github.com/geekymahar/emeet-pixy-macos/internal/ipc"
)

const testPort = 8377
const host = "127.0.0.1:8377"

type fakeBackend struct {
	mu      sync.Mutex
	status  ipc.Status
	cfg     config.Config
	done    []ipc.Request
	saved   []config.Config
	fail    string
	saveErr error
	events  []Event
}

func newBackend() *fakeBackend {
	return &fakeBackend{
		cfg: config.Default(),
		status: ipc.Status{State: "idle", DeviceConnected: true, Model: "EMEET PIXY", USBID: "328f:00c0",
			Camera: "idle", MicPresent: true, ControlChannel: "ok", Automation: true, SmartParking: true, ParkTimeoutSeconds: 10, Mode: "manual"},
	}
}

func (b *fakeBackend) Status() *ipc.Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.status
	return &st
}
func (b *fakeBackend) Do(r ipc.Request) ipc.Response {
	b.mu.Lock()
	defer b.mu.Unlock()
	if r.Cmd != ipc.CmdPicture { // a read, made for every page
		b.done = append(b.done, r)
	}
	if b.fail != "" {
		return ipc.Response{Error: b.fail}
	}
	if r.Cmd == ipc.CmdPicture || r.Cmd == ipc.CmdPictureSet {
		return ipc.Response{OK: true, Picture: []ipc.PictureControl{
			{Name: "brightness", Current: 128, Min: 0, Max: 255, Default: 128, Target: 140, Manual: true},
			{Name: "backlight", Current: 1, Min: 1, Max: 2, Default: 1, Target: 1},
			{Name: "zoom", Current: 100, Min: 100, Max: 150, Default: 100, Target: 100},
			{Name: "focus-auto", Current: 1, Min: 0, Max: 1, Default: 1, Target: 1},
			{Name: "flicker", Current: 1, Min: 0, Max: 2, Default: 1, Target: 1},
		}}
	}
	return ipc.Response{OK: true}
}
func (b *fakeBackend) Config() config.Config { b.mu.Lock(); defer b.mu.Unlock(); return b.cfg }
func (b *fakeBackend) SetConfig(c config.Config) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.saveErr != nil {
		return b.saveErr
	}
	b.cfg = c
	b.saved = append(b.saved, c)
	return nil
}
func (b *fakeBackend) Events() []Event { b.mu.Lock(); defer b.mu.Unlock(); return b.events }
func (b *fakeBackend) calls() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.done) + len(b.saved)
}

type client struct {
	t      *testing.T
	s      *Server
	cookie *http.Cookie
}

type opts struct {
	host, origin, referer, fetchSite string
	remote                           string // the peer address; this Mac when empty
	noOrigin, noCookie               bool
}

func (c *client) do(method, target string, form url.Values, o opts) *httptest.ResponseRecorder {
	c.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r := httptest.NewRequest(method, target, body)
	r.Host = host
	r.RemoteAddr = "127.0.0.1:50000"
	if o.remote != "" {
		r.RemoteAddr = o.remote
	}
	if o.host == "-" { // a request with no Host at all
		r.Host = ""
	} else if o.host != "" {
		r.Host = o.host
	}
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if method == http.MethodPost && !o.noOrigin {
		origin := "http://" + host
		if o.origin != "" {
			origin = o.origin
		}
		r.Header.Set("Origin", origin)
	}
	if o.referer != "" {
		r.Header.Set("Referer", o.referer)
	}
	if o.fetchSite != "" {
		r.Header.Set("Sec-Fetch-Site", o.fetchSite)
	}
	if c.cookie != nil && !o.noCookie {
		r.AddCookie(c.cookie)
	}
	w := httptest.NewRecorder()
	c.s.ServeHTTP(w, r)
	return w
}

func (c *client) get(target string) *httptest.ResponseRecorder {
	return c.do(http.MethodGet, target, nil, opts{})
}

func (c *client) csrf() string { return c.s.csrf(hashToken(c.cookie.Value)) }

func setup(t *testing.T) (*client, *fakeBackend) {
	t.Helper()
	b := newBackend()
	s, err := New(b, testPort, "")
	if err != nil {
		t.Fatal(err)
	}
	return &client{t: t, s: s}, b
}

// signedIn opens the dashboard once, as a browser on this Mac does, and
// keeps the session cookie that the first page hands out.
func signedIn(t *testing.T) (*client, *fakeBackend) {
	t.Helper()
	c, b := setup(t)
	w := c.get("/")
	if w.Code != http.StatusOK {
		t.Fatalf("first page = %d", w.Code)
	}
	for _, ck := range w.Result().Cookies() {
		if ck.Name == cookieName {
			c.cookie = ck
		}
	}
	if c.cookie == nil {
		t.Fatal("no session cookie")
	}
	return c, b
}

func TestDashboardOpensWithoutSignIn(t *testing.T) {
	c, _ := setup(t)
	if got := c.s.URL(); got != "http://pixy.localhost:8377/" {
		t.Fatalf("URL = %q", got)
	}
	if w := c.get("/picture"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("old Picture address: %d to %q", w.Code, w.Header().Get("Location"))
	}
	for _, p := range []string{"/", "/settings"} {
		w := c.get(p)
		if w.Code != http.StatusOK || len(w.Result().Cookies()) != 1 {
			t.Fatalf("GET %s: %d, cookies %d", p, w.Code, len(w.Result().Cookies()))
		}
		ck := w.Result().Cookies()[0]
		if !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/" || len(ck.Value) < 40 || ck.MaxAge < 300*24*3600 {
			t.Fatalf("cookie not locked down: %+v", ck)
		}
	}
	if w := c.get("/status.json"); w.Code != http.StatusOK || len(w.Result().Cookies()) != 0 {
		t.Fatalf("status.json: %d", w.Code)
	}
}

func TestOnlyThisMacIsAnswered(t *testing.T) {
	c, b := signedIn(t)
	for _, remote := range []string{"192.0.2.20:40000", "198.51.100.7:40000", "203.0.113.9:40000", "[fe80::1]:40000", "garbage"} {
		for _, p := range []string{"/", "/settings", "/status.json", "/static/app.css"} {
			if w := c.do(http.MethodGet, p, nil, opts{remote: remote}); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "328f") {
				t.Errorf("GET %s from %s: %d", p, remote, w.Code)
			}
		}
		if w := c.do(http.MethodPost, "/action", url.Values{"do": {"park"}, "csrf": {c.csrf()}}, opts{remote: remote}); w.Code != http.StatusForbidden {
			t.Errorf("POST from %s: %d", remote, w.Code)
		}
	}
	if b.calls() != 0 {
		t.Fatalf("a request from another device reached the camera: %d calls", b.calls())
	}
	if w := c.do(http.MethodGet, "/", nil, opts{remote: "[::1]:40000"}); w.Code != http.StatusOK {
		t.Fatalf("IPv6 loopback: %d", w.Code)
	}
}

func TestSessionExpires(t *testing.T) {
	c, b := signedIn(t)
	old := c.csrf()
	now := time.Now().Add(sessionLife + time.Minute)
	c.s.now = func() time.Time { return now }
	if w := c.do(http.MethodPost, "/action", url.Values{"do": {"park"}, "csrf": {old}}, opts{}); w.Code != http.StatusForbidden || b.calls() != 0 {
		t.Fatalf("expired session: %d", w.Code)
	}
}

func TestChangesNeedASessionAndItsToken(t *testing.T) {
	c, b := setup(t)
	w := c.do(http.MethodPost, "/action", url.Values{"do": {"park"}}, opts{})
	if w.Code != http.StatusForbidden || b.calls() != 0 {
		t.Fatalf("POST without session: %d, backend calls %d", w.Code, b.calls())
	}
	c.cookie = &http.Cookie{Name: cookieName, Value: "forged"}
	w = c.do(http.MethodPost, "/action", url.Values{"do": {"park"}, "csrf": {c.csrf()}}, opts{})
	if w.Code != http.StatusForbidden || b.calls() != 0 {
		t.Fatalf("forged cookie: %d, backend calls %d", w.Code, b.calls())
	}
}

func TestHostHeaderIsChecked(t *testing.T) {
	c, _ := signedIn(t)
	for _, h := range []string{"evil.example:8377", "127.0.0.1", "127.0.0.1:9999", "203.0.113.5:8377", "localhost.evil.example:8377", "pixy.localhost:9999", "pixy.localhost.evil.example:8377", "evil.pixy.localhost:8377", "-"} {
		for _, p := range []string{"/", "/static/app.css", "/status.json"} {
			if w := c.do(http.MethodGet, p, nil, opts{host: h}); w.Code != http.StatusForbidden {
				t.Errorf("Host %q GET %s: %d, want 403", h, p, w.Code)
			}
		}
	}
	if w := c.do(http.MethodGet, "/", nil, opts{host: "pixy.localhost:8377"}); w.Code != http.StatusOK {
		t.Errorf("pixy.localhost: %d", w.Code)
	}
	if w := c.do(http.MethodGet, "/", nil, opts{host: "localhost:8377"}); w.Code != http.StatusOK {
		t.Errorf("localhost: %d", w.Code)
	}
}

func TestCrossSiteAndTokenlessPostsAreRefused(t *testing.T) {
	c, b := signedIn(t)
	good := url.Values{"do": {"park"}, "csrf": {c.csrf()}}
	cases := map[string]struct {
		form url.Values
		o    opts
	}{
		"other origin":         {good, opts{origin: "http://evil.example"}},
		"other port":           {good, opts{origin: "http://127.0.0.1:9999"}},
		"https origin":         {good, opts{origin: "https://127.0.0.1:8377"}},
		"null origin":          {good, opts{origin: "null"}},
		"no origin no referer": {good, opts{noOrigin: true}},
		"foreign referer":      {good, opts{noOrigin: true, referer: "http://evil.example/x"}},
		"cross-site fetch":     {good, opts{fetchSite: "cross-site"}},
		"same-site fetch":      {good, opts{fetchSite: "same-site"}},
		"no token":             {url.Values{"do": {"park"}}, opts{}},
		"wrong token":          {url.Values{"do": {"park"}, "csrf": {strings.Repeat("0", 64)}}, opts{}},
	}
	for name, tc := range cases {
		if w := c.do(http.MethodPost, "/action", tc.form, tc.o); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", name, w.Code)
		}
	}
	if b.calls() != 0 {
		t.Fatalf("backend reached %d times by refused requests", b.calls())
	}
	// A token from another session is no use.
	other, _ := signedIn(t)
	if c.csrf() == other.csrf() {
		t.Fatal("two sessions share a CSRF token")
	}
	// Same-origin Referer alone is accepted (older browsers send no Origin).
	if w := c.do(http.MethodPost, "/action", good, opts{noOrigin: true, referer: "http://" + host + "/"}); w.Code != http.StatusSeeOther {
		t.Fatalf("same-origin referer: %d", w.Code)
	}
}

func TestGetNeverChangesAnything(t *testing.T) {
	c, b := signedIn(t)
	for _, p := range []string{"/action?do=park&csrf=" + c.csrf(), "/action", "/logout", "/settings?automation=on&csrf=" + c.csrf()} {
		c.get(p)
	}
	if b.calls() != 0 {
		t.Fatalf("a GET reached the backend %d times", b.calls())
	}
	if w := c.get("/action"); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /action: %d", w.Code)
	}
	if w := c.get("/"); w.Code != http.StatusOK {
		t.Fatal("GET /logout signed the user out")
	}
	for _, m := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions, "TRACE"} {
		if w := c.do(m, "/action", nil, opts{}); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", m, w.Code)
		}
	}
}

func TestActionsMapToTheFixedCommandSet(t *testing.T) {
	c, b := signedIn(t)
	for name, a := range actions {
		if name == "move-left" || name == "move-right" { // swapped by the mirror setting, see TestArrowsFollowThePictureAndMirrorSwapsThem
			continue
		}
		w := c.do(http.MethodPost, "/action", url.Values{"do": {name}, "csrf": {c.csrf()}}, opts{})
		if w.Code != http.StatusSeeOther {
			t.Fatalf("%s: %d", name, w.Code)
		}
		got := b.done[len(b.done)-1]
		if got.Cmd != a.req.Cmd || got.Arg != a.req.Arg || (a.req.On != nil) != (got.On != nil) || (got.On != nil && *got.On != *a.req.On) {
			t.Errorf("%s sent %+v", name, got)
		}
	}
	before := b.calls()
	for _, bad := range []string{"", "raw", "hid:0901", "park;wake", "../park"} {
		w := c.do(http.MethodPost, "/action", url.Values{"do": {bad}, "csrf": {c.csrf()}}, opts{})
		if w.Code != http.StatusBadRequest {
			t.Errorf("action %q: %d, want 400", bad, w.Code)
		}
	}
	if b.calls() != before {
		t.Fatal("an unknown action reached the backend")
	}
}

func TestActionMessageSurvivesAutoReloadThenExpires(t *testing.T) {
	c, b := signedIn(t)
	now := time.Now()
	c.s.now = func() time.Time { return now }
	b.fail = "hardware Privacy Mode is on <script>"
	c.do(http.MethodPost, "/action", url.Values{"do": {"park"}, "csrf": {c.csrf()}}, opts{})
	want := "Not done: hardware Privacy Mode is on &lt;script&gt;"
	// The page reloads itself on a state change; the message must still be there.
	for i := 0; i < 3; i++ {
		if !strings.Contains(c.get("/").Body.String(), want) {
			t.Fatalf("view %d: failure not shown, or not escaped", i+1)
		}
	}
	now = now.Add(flashLife + time.Second)
	if strings.Contains(c.get("/").Body.String(), "Not done") {
		t.Fatal("message still shown after it expired")
	}
}

func TestOversizedBodyIsRefused(t *testing.T) {
	c, b := signedIn(t)
	form := url.Values{"do": {"park"}, "csrf": {c.csrf()}, "pad": {strings.Repeat("a", 2*maxBodyBytes)}}
	if w := c.do(http.MethodPost, "/action", form, opts{}); w.Code != http.StatusBadRequest {
		t.Fatalf("oversized: %d", w.Code)
	}
	if b.calls() != 0 {
		t.Fatal("oversized request reached the backend")
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	c, _ := signedIn(t)
	for _, p := range []string{"/", "/settings", "/static/app.css", "/static/app.js", "/nope", "/status.json"} {
		h := c.get(p).Header()
		csp := h.Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "script-src 'self'", "style-src 'self'", "frame-ancestors 'none'", "form-action 'self'", "base-uri 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: CSP lacks %q", p, want)
			}
		}
		if strings.Contains(csp, "unsafe") || strings.Contains(csp, "http") || strings.Contains(csp, "*") {
			t.Errorf("%s: CSP too loose: %s", p, csp)
		}
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "DENY" ||
			h.Get("Referrer-Policy") != "same-origin" || h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: headers missing: %v", p, h)
		}
	}
}

func TestPagesUseNoRemoteOrInlineCode(t *testing.T) {
	c, b := signedIn(t)
	b.events = []Event{{Time: time.Now(), From: "idle", To: "parked"}}
	pages := map[string]string{"/": c.get("/").Body.String(), "/settings": c.get("/settings").Body.String()}
	pages["/picture"] = c.get("/picture").Body.String()
	for _, name := range []string{"app.css", "tokens.css", "base.css", "app.js"} {
		w := c.get("/static/" + name)
		if w.Code != http.StatusOK {
			t.Fatalf("static %s: %d", name, w.Code)
		}
		pages[name] = w.Body.String()
	}
	for name, body := range pages {
		low := strings.ToLower(body)
		for _, banned := range []string{"http://", "https://", "//cdn", "<style", "style=\"", "onclick=", "onload=", "javascript:", "eval(", "innerhtml"} {
			if strings.Contains(low, banned) {
				t.Errorf("%s contains %q", name, banned)
			}
		}
		if strings.HasSuffix(name, ".html") || name == "/" || name == "/settings" || name == "/picture" {
			if n := strings.Count(low, "<script"); n != strings.Count(low, "<script src=\"/static/") {
				t.Errorf("%s has an inline script", name)
			}
		}
	}
}

func TestStatusPageShowsStateAndCapabilities(t *testing.T) {
	c, b := signedIn(t)
	tile := func(body, key, rest string) bool {
		return strings.Contains(body, `value="mode-`+key+`" class="mode" `+rest)
	}
	body := c.get("/").Body.String()
	for _, want := range []string{"Right now", "Lens up", "EMEET PIXY", "328f:00c0", "goes down after 10 seconds", "No changes yet"} {
		if !strings.Contains(body, want) {
			t.Errorf("status page lacks %q", want)
		}
	}
	tilesOff := func(body string) int {
		return strings.Count(body, `class="mode" aria-pressed="false" disabled`) + strings.Count(body, `class="mode" aria-pressed="true" disabled`)
	}
	if tilesOff(body) != 0 || strings.Contains(body, `class="joy-btn joy-up" aria-label="Up" disabled`) {
		t.Error("a mode or the arrow pad is disabled although everything is available")
	}
	if strings.Count(body, `aria-pressed="true"`) < 1 || !tile(body, "manual", `aria-pressed="true">`) || strings.Count(body, `class="mode" aria-pressed="true"`) != 1 {
		t.Error("exactly one mode tile, Manual, must be shown as chosen")
	}

	b.mu.Lock()
	b.status.ControlChannel = "busy"
	b.mu.Unlock()
	body = c.get("/").Body.String()
	if tilesOff(body) != 3 || !strings.Contains(body, "Quit EMEET STUDIO") ||
		!tile(body, "auto", `aria-pressed="false" disabled`) || !tile(body, "privacy", `aria-pressed="false" disabled`) || !tile(body, "down", `aria-pressed="false">`) {
		t.Errorf("busy channel: want Automatic, Manual and Privacy disabled with a reason; disabled count %d", tilesOff(body))
	}

	b.mu.Lock()
	b.status = ipc.Status{State: "disconnected", Camera: "unknown", ControlChannel: "unavailable", Mode: "manual"}
	b.mu.Unlock()
	body = c.get("/").Body.String()
	if !strings.Contains(body, "Connect the camera") || !tile(body, "down", `aria-pressed="false" disabled`) || !tile(body, "off", `aria-pressed="false">`) ||
		strings.Contains(body, "joy-btn") {
		t.Error("no camera: every mode but Off must be disabled, and there must be no arrows")
	}

	b.mu.Lock()
	b.status = newBackend().status
	b.status.State, b.status.HardwarePrivacy, b.status.Mode = "hardware-privacy", true, "privacy"
	b.mu.Unlock()
	body = c.get("/").Body.String()
	if !tile(body, "privacy", `aria-pressed="true">`) || !strings.Contains(body, "<dd>muted</dd>") || !strings.Contains(body, "The arrows are off in Privacy mode") ||
		strings.Contains(body, "stay-up-on") {
		t.Error("privacy mode not reflected in the page")
	}

	b.mu.Lock()
	b.status = newBackend().status
	b.status.State, b.status.Parked, b.status.Mode = "parked", true, "down"
	b.mu.Unlock()
	body = c.get("/").Body.String()
	if !tile(body, "down", `aria-pressed="true">`) || !strings.Contains(body, "also when an app starts the camera. The microphone is on.") || !strings.Contains(body, "The arrows are off in Lens down mode") {
		t.Error("lens down mode not reflected in the page")
	}
}

func TestModeTilesSendOneModeCommand(t *testing.T) {
	c, b := signedIn(t)
	for _, m := range []string{"auto", "manual", "down", "privacy", "off"} {
		w := c.do(http.MethodPost, "/action", url.Values{"do": {"mode-" + m}, "csrf": {c.csrf()}}, opts{})
		got := b.done[len(b.done)-1]
		if w.Code != http.StatusSeeOther || got.Cmd != ipc.CmdMode || got.Arg != m {
			t.Errorf("%s: %d, sent %+v", m, w.Code, got)
		}
	}
}

func TestSignatureFollowsStatusAndEvents(t *testing.T) {
	c, b := signedIn(t)
	first := c.get("/status.json").Body.String()
	if c.get("/status.json").Body.String() != first {
		t.Fatal("signature changes without a change")
	}
	b.mu.Lock()
	b.status.State = "parked"
	b.mu.Unlock()
	second := c.get("/status.json").Body.String()
	if second == first {
		t.Fatal("signature ignores a state change")
	}
	b.mu.Lock()
	b.events = []Event{{Time: time.Now(), From: "idle", To: "parked"}}
	b.mu.Unlock()
	if c.get("/status.json").Body.String() == second {
		t.Fatal("signature ignores a new event")
	}
	if strings.Contains(second, "EMEET") || strings.Contains(second, "state") {
		t.Fatal("status.json exposes more than the signature")
	}
}

func settingsForm(c *client) url.Values {
	return url.Values{"csrf": {c.csrf()}, "park_timeout_seconds": {"30"}}
}

func TestSettingsAreValidatedAndSaved(t *testing.T) {
	c, b := signedIn(t)
	w := c.do(http.MethodPost, "/settings", settingsForm(c), opts{})
	if w.Code != http.StatusSeeOther || len(b.saved) != 1 {
		t.Fatalf("save: %d, saved %d", w.Code, len(b.saved))
	}
	got := b.saved[0]
	// The mode switches are not on this page: they keep their values.
	if !got.Automation || !got.SmartParking || !got.AutoWake || !got.TrackingOnWake || got.WakeFromPrivacy || got.ParkTimeoutSeconds != 30 ||
		got.ParkTiltDegrees != config.DefaultParkTilt || got.DashboardPort != config.DefaultDashboardPort {
		t.Fatalf("saved = %+v", got)
	}
	if !strings.Contains(c.get("/settings").Body.String(), "Settings saved.") {
		t.Fatal("no confirmation")
	}

	bad := map[string][2]string{
		"negative delay": {"park_timeout_seconds", "-7"},
		"not a number":   {"park_timeout_seconds", "soon"},
		"overflow":       {"park_timeout_seconds", "99999999999999999999"},
	}
	for name, kv := range bad {
		f := settingsForm(c)
		f.Set(kv[0], kv[1])
		w := c.do(http.MethodPost, "/settings", f, opts{})
		if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "Not saved") {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if len(b.saved) != 1 {
		t.Fatalf("an invalid form was saved (%d saves)", len(b.saved))
	}

	b.saveErr = errors.New("disk full")
	c.do(http.MethodPost, "/settings", settingsForm(c), opts{})
	if !strings.Contains(c.get("/settings").Body.String(), "disk full") {
		t.Fatal("save error not shown")
	}
}

func TestSessionsAreCapped(t *testing.T) {
	c, _ := setup(t)
	for i := 0; i < maxSessions+5; i++ {
		if _, err := c.s.newSession(); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(c.s.sessions); n > maxSessions {
		t.Fatalf("%d sessions kept, cap is %d", n, maxSessions)
	}
}

func TestListensOnLoopbackOnly(t *testing.T) {
	c, _ := setup(t)
	if c.s.Addr() != "127.0.0.1:8377" {
		t.Fatalf("Addr = %q", c.s.Addr())
	}
}

func TestSessionSurvivesARestartAndStoresNoCookieValue(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sessions.json")
	b := newBackend()
	first, err := New(b, testPort, file)
	if err != nil {
		t.Fatal(err)
	}
	c := &client{t: t, s: first}
	c.cookie = c.get("/").Result().Cookies()[0]
	raw, err := os.ReadFile(file)
	if err != nil || strings.Contains(string(raw), c.cookie.Value) {
		t.Fatalf("session file missing or holds the cookie value: %v", err)
	}
	if info, _ := os.Stat(file); info.Mode().Perm() != 0o600 {
		t.Fatalf("session file mode %v", info.Mode().Perm())
	}
	token := c.csrf()

	second, err := New(b, testPort, file) // the service restarted
	if err != nil {
		t.Fatal(err)
	}
	c.s = second
	if w := c.get("/"); w.Code != http.StatusOK || len(w.Result().Cookies()) != 0 {
		t.Fatalf("after restart: %d, new cookies %d; want the same session", w.Code, len(w.Result().Cookies()))
	}
	_ = token
}

func TestCameraPanelIsOnEveryPage(t *testing.T) {
	c, b := signedIn(t)
	for _, p := range []string{"/", "/settings"} {
		w := c.get(p)
		body := w.Body.String()
		for _, want := range []string{`id="video"`, `id="controls"`, `id="view"`, `type="range"`, `min="0"`, `max="255"`, `value="140"`, "by hand", "Studio light", "Low light", "Vivid", "Mirror", "Save position", "/static/app.js"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q", p, want)
			}
		}
		if !strings.Contains(w.Header().Get("Permissions-Policy"), "camera=(self)") || !strings.Contains(w.Header().Get("Permissions-Policy"), "microphone=()") {
			t.Errorf("Permissions-Policy = %q", w.Header().Get("Permissions-Policy"))
		}
	}

	w := c.do(http.MethodPost, "/picture", url.Values{"csrf": {c.csrf()}, "set": {"contrast"}, "value": {"150"}}, opts{})
	got := b.done[len(b.done)-1]
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" || got.Cmd != ipc.CmdPictureSet || got.Arg != "contrast" || got.Value == nil || *got.Value != 150 {
		t.Fatalf("set: %d, sent %+v", w.Code, got)
	}
	w = c.do(http.MethodPost, "/picture", url.Values{"csrf": {c.csrf()}, "set": {"contrast"}, "value": {"150"}, "auto": {"contrast"}}, opts{referer: "http://" + host + "/settings"})
	got = b.done[len(b.done)-1]
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings" || got.Arg != "contrast" || got.Value != nil {
		t.Fatalf("auto from Settings: %d to %q, sent %+v", w.Code, w.Header().Get("Location"), got)
	}
	for _, bad := range []string{"", "lots", "1.5", "99999999999999999999"} {
		n := len(b.done)
		if w := c.do(http.MethodPost, "/picture", url.Values{"csrf": {c.csrf()}, "set": {"contrast"}, "value": {bad}}, opts{}); w.Code != http.StatusBadRequest || len(b.done) != n {
			t.Errorf("value %q: %d", bad, w.Code)
		}
	}
	if w := c.do(http.MethodPost, "/picture", url.Values{"set": {"contrast"}, "value": {"1"}}, opts{}); w.Code != http.StatusForbidden {
		t.Errorf("no form token: %d", w.Code)
	}
}

func TestArrowsFollowThePictureAndMirrorSwapsThem(t *testing.T) {
	c, b := signedIn(t)
	press := func(do string) string {
		c.do(http.MethodPost, "/action", url.Values{"csrf": {c.csrf()}, "do": {do}}, opts{})
		return b.done[len(b.done)-1].Arg
	}
	if l, r, u := press("move-left"), press("move-right"), press("move-up"); l != "right" || r != "left" || u != "up" {
		t.Fatalf("unmirrored: left sent %q, right sent %q, up sent %q", l, r, u)
	}
	if w := c.do(http.MethodPost, "/action", url.Values{"csrf": {c.csrf()}, "do": {"mirror-on"}}, opts{}); w.Code != http.StatusSeeOther || len(b.saved) != 1 || !b.saved[0].MirrorPreview {
		t.Fatalf("mirror on: %d, saved %+v", w.Code, b.saved)
	}
	if l, r := press("move-left"), press("move-right"); l != "left" || r != "right" {
		t.Fatalf("mirrored: left sent %q, right sent %q", l, r)
	}
	if body := c.get("/").Body.String(); !strings.Contains(body, `data-mirror="true"`) || !strings.Contains(body, `value="mirror-off"`) {
		t.Error("the page does not show the mirror as on")
	}
}

func TestAutomaticHasNoArrowsAndSomeModesNoPicture(t *testing.T) {
	c, b := signedIn(t)
	set := func(mode string) string {
		b.mu.Lock()
		b.status.Mode = mode
		b.mu.Unlock()
		return c.get("/").Body.String()
	}
	if body := set("auto"); strings.Contains(body, "joy-btn") || strings.Contains(body, "Save position<") || !strings.Contains(body, "does not report where the lens points") {
		t.Error("Automatic must show no arrow pad, and say why no position is shown")
	}
	if body := set("manual"); !strings.Contains(body, "joy-btn") || !strings.Contains(body, `data-preview-why=""`) {
		t.Error("Manual must show the arrow pad and allow the picture")
	}
	for mode, why := range map[string]string{"privacy": "No picture in Privacy mode", "down": "No picture in Lens down mode"} {
		if body := set(mode); !strings.Contains(body, `data-preview-why="`+why) {
			t.Errorf("%s: the page must not start the camera", mode)
		}
	}
}

func TestOffModeDisablesTheArrowsButNotTheModes(t *testing.T) {
	c, b := signedIn(t)
	b.mu.Lock()
	b.status.Automation, b.status.Mode = false, "off"
	b.mu.Unlock()
	body := c.get("/").Body.String()
	if !strings.Contains(body, "sends nothing to the camera") || !strings.Contains(body, "The arrows are off because the mode is Off") {
		t.Error("off mode is not explained")
	}
	if !strings.Contains(body, `value="mode-off" class="mode" aria-pressed="true">`) || !strings.Contains(body, `value="mode-auto" class="mode" aria-pressed="false">`) {
		t.Error("Off must be shown as chosen and the other modes must stay available")
	}
}

func TestKeyboardShortcutGoesThroughTheServiceCheck(t *testing.T) {
	c, b := signedIn(t)
	post := func(f url.Values) *httptest.ResponseRecorder {
		f.Set("csrf", c.csrf())
		return c.do(http.MethodPost, "/hotkey", f, opts{})
	}
	w := post(url.Values{"combo": {" Control+Option+cmd+u "}})
	if got := b.done[len(b.done)-1]; w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings" || got.Cmd != ipc.CmdHotkey || got.Arg != "ctrl+opt+cmd+U" {
		t.Fatalf("set: %d, sent %+v", w.Code, got)
	}
	if body := c.get("/settings").Body.String(); !strings.Contains(body, "Keyboard shortcut set: \u2303\u2325\u2318U.") {
		t.Error("no confirmation with the keys shown")
	}
	n := len(b.done)
	for _, bad := range []string{"cmd+U", "ctrl+opt+space", "<script>"} {
		if w := post(url.Values{"combo": {bad}}); w.Code != http.StatusSeeOther || len(b.done) != n {
			t.Errorf("%q reached the service", bad)
		}
		if body := c.get("/settings").Body.String(); !strings.Contains(body, "Not done:") || strings.Contains(body, "<script>") {
			t.Errorf("%q: no refusal shown", bad)
		}
	}
	b.mu.Lock()
	b.fail = "\u2303\u2325\u2318U is already a macOS shortcut. Try other keys."
	b.mu.Unlock()
	post(url.Values{"combo": {"ctrl+opt+cmd+U"}})
	if body := c.get("/settings").Body.String(); !strings.Contains(body, "already a macOS shortcut. Try other keys.") {
		t.Error("a taken combination is not reported")
	}
	b.mu.Lock()
	b.fail = ""
	b.mu.Unlock()
	post(url.Values{"combo": {"ctrl+opt+cmd+U"}, "clear": {"1"}})
	if got := b.done[len(b.done)-1]; got.Cmd != ipc.CmdHotkey || got.Arg != "" {
		t.Fatalf("remove sent %+v", got)
	}
	if body := c.get("/settings").Body.String(); !strings.Contains(body, `data-record`) || !strings.Contains(body, `name="combo"`) {
		t.Error("settings page lacks the recorder or its plain field")
	}
}

func TestPositionsLockSettingAndQualityOnThePages(t *testing.T) {
	c, b := signedIn(t)
	b.mu.Lock()
	b.status.Positions = []ipc.Position{{Name: "Desk", Pan: 10, Tilt: -20, Active: true}, {Name: "Standing", Pan: 0, Tilt: 5}}
	b.mu.Unlock()
	body := c.get("/").Body.String()
	for _, want := range []string{`name="name" value="Desk" class="btn" aria-pressed="true"`, `value="Standing"`, `value="position-save"`, `data-quality`, `<option value="2160">4K</option>`, `data-size`} {
		if !strings.Contains(body, want) {
			t.Errorf("status page lacks %q", want)
		}
	}
	body = c.get("/settings").Body.String()
	for _, want := range []string{`name="park_on_lock" checked`, `name="menu_bar" checked`, `value="position-delete"`} {
		if !strings.Contains(body, want) {
			t.Errorf("settings page lacks %q", want)
		}
	}

	w := c.do(http.MethodPost, "/action", url.Values{"csrf": {c.csrf()}, "do": {"position-go"}, "name": {"Standing"}}, opts{})
	got := b.done[len(b.done)-1]
	if w.Code != http.StatusSeeOther || got.Cmd != ipc.CmdPosGo || got.Arg != "Standing" {
		t.Fatalf("go: %d, sent %+v", w.Code, got)
	}
	n := len(b.done)
	c.do(http.MethodPost, "/action", url.Values{"csrf": {c.csrf()}, "do": {"position-save"}, "name": {"<script>"}}, opts{})
	if len(b.done) != n {
		t.Fatal("a bad position name reached the service")
	}

	// Saving settings without the two boxes ticked switches them off.
	c.do(http.MethodPost, "/settings", url.Values{"csrf": {c.csrf()}, "park_timeout_seconds": {"10"}}, opts{})
	if len(b.saved) == 0 || b.saved[len(b.saved)-1].ParkOnLock || b.saved[len(b.saved)-1].MenuBar {
		t.Fatal("unticked settings were not saved as off")
	}
}

func TestNewCameraControlsGesturesAndAudioOnThePage(t *testing.T) {
	c, b := signedIn(t)
	b.mu.Lock()
	b.status.Gesture, b.status.AudioMode = "on", "live"
	b.mu.Unlock()
	body := c.get("/").Body.String()
	for _, want := range []string{
		`id="c-zoom" name="value" min="100" max="150" value="100"`, ">Zoom<", ">Auto focus<",
		`name="value" value="1" class="btn" aria-pressed="true">50 Hz`, `aria-pressed="false">60 Hz`,
		`value="gesture-on" class="btn" aria-pressed="true"`, `value="audio-live" class="btn" aria-pressed="true"`, `value="audio-original" class="btn" aria-pressed="false"`,
		`>Reset</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	w := c.do(http.MethodPost, "/action", url.Values{"csrf": {c.csrf()}, "do": {"audio-original"}}, opts{})
	got := b.done[len(b.done)-1]
	if w.Code != http.StatusSeeOther || got.Cmd != ipc.CmdAudio || got.Arg != "original" {
		t.Fatalf("audio: %d, sent %+v", w.Code, got)
	}
	c.do(http.MethodPost, "/action", url.Values{"csrf": {c.csrf()}, "do": {"gesture-off"}}, opts{})
	if got = b.done[len(b.done)-1]; got.Cmd != ipc.CmdGesture || got.On == nil || *got.On {
		t.Fatalf("gesture: sent %+v", got)
	}

	// In Privacy mode the two switches are shown but cannot be pressed.
	b.mu.Lock()
	b.status.HardwarePrivacy = true
	b.mu.Unlock()
	if body = c.get("/").Body.String(); !strings.Contains(body, `value="gesture-on" class="btn" aria-pressed="true" disabled`) {
		t.Error("gesture switch must be disabled in Privacy mode")
	}
}

func TestSavePositionUpdatesTheSelectedOneOrAsksForAName(t *testing.T) {
	c, b := signedIn(t)
	b.mu.Lock()
	b.status.Mode = "manual"
	b.status.Positions = []ipc.Position{{Name: "Desk", Pan: 10, Tilt: -20, Active: true}, {Name: "Standing", Pan: 0, Tilt: 5}}
	b.mu.Unlock()
	body := c.get("/").Body.String()
	if strings.Count(body, ">Save position<") != 1 || strings.Contains(body, ">Save as<") {
		t.Error("there must be exactly one Save position button and no Save as")
	}
	if !strings.Contains(body, `<input type="hidden" name="name" value="Desk">`) || strings.Contains(body, `id="spot-name"`) || strings.Contains(body, " data-ask") {
		t.Error("with Desk in use, Save position must update Desk and ask for no name")
	}
	b.mu.Lock()
	b.status.Positions = []ipc.Position{{Name: "Desk", Pan: 10, Tilt: -20}}
	b.mu.Unlock()
	body = c.get("/").Body.String()
	if !strings.Contains(body, `id="spot-name"`) || !strings.Contains(body, " data-ask") || strings.Count(body, ">Save position<") != 1 {
		t.Error("with no saved position in use, Save position must ask for a name")
	}
}
