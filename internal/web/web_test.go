package web

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
			Camera: "idle", MicPresent: true, ControlChannel: "ok", Automation: true, SmartParking: true, ParkTimeoutSeconds: 10},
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
	b.done = append(b.done, r)
	if b.fail != "" {
		return ipc.Response{Error: b.fail}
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

func (c *client) csrf() string { return c.s.csrf(c.cookie.Value) }

func setup(t *testing.T) (*client, *fakeBackend) {
	t.Helper()
	b := newBackend()
	s, err := New(b, testPort)
	if err != nil {
		t.Fatal(err)
	}
	return &client{t: t, s: s}, b
}

func signedIn(t *testing.T) (*client, *fakeBackend) {
	t.Helper()
	c, b := setup(t)
	link, err := c.s.LoginURL()
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link)
	w := c.get(u.RequestURI())
	if w.Code != http.StatusSeeOther {
		t.Fatalf("login status = %d", w.Code)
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

func TestLoginLinkWorksOnceAndCookieIsLockedDown(t *testing.T) {
	c, _ := setup(t)
	link, _ := c.s.LoginURL()
	if !strings.HasPrefix(link, "http://pixy.localhost:8377/login?t=") {
		t.Fatalf("link = %q", strings.SplitN(link, "=", 2)[0])
	}
	u, _ := url.Parse(link)
	w := c.get(u.RequestURI())
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("first use: %d to %q", w.Code, w.Header().Get("Location"))
	}
	ck := w.Result().Cookies()[0]
	if !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/" || len(ck.Value) < 40 {
		t.Fatalf("cookie not locked down: %+v", ck)
	}
	if w := c.get(u.RequestURI()); w.Code != http.StatusUnauthorized {
		t.Fatalf("second use of the link: %d, want 401", w.Code)
	}
	if w := c.get("/login?t=guess"); w.Code != http.StatusUnauthorized {
		t.Fatalf("guessed link: %d", w.Code)
	}
	if w := c.get("/login"); w.Code != http.StatusUnauthorized {
		t.Fatalf("empty link: %d", w.Code)
	}
}

func TestLoginLinkExpires(t *testing.T) {
	c, _ := setup(t)
	now := time.Now()
	c.s.now = func() time.Time { return now }
	link, _ := c.s.LoginURL()
	u, _ := url.Parse(link)
	now = now.Add(ticketLife + time.Second)
	if w := c.get(u.RequestURI()); w.Code != http.StatusUnauthorized {
		t.Fatalf("expired link: %d", w.Code)
	}
}

func TestSessionExpires(t *testing.T) {
	c, _ := signedIn(t)
	now := time.Now().Add(sessionLife + time.Minute)
	c.s.now = func() time.Time { return now }
	if w := c.get("/"); w.Code != http.StatusUnauthorized {
		t.Fatalf("expired session: %d", w.Code)
	}
}

func TestPagesNeedASession(t *testing.T) {
	c, b := setup(t)
	for _, p := range []string{"/", "/settings", "/status.json"} {
		w := c.get(p)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without session: %d", p, w.Code)
		}
		if strings.Contains(w.Body.String(), "Lens state") || strings.Contains(w.Body.String(), "328f") || strings.Contains(w.Body.String(), "csrf") {
			t.Errorf("GET %s leaks device data without a session", p)
		}
	}
	w := c.do(http.MethodPost, "/action", url.Values{"do": {"park"}}, opts{})
	if w.Code != http.StatusUnauthorized || b.calls() != 0 {
		t.Fatalf("POST without session: %d, backend calls %d", w.Code, b.calls())
	}
	c.cookie = &http.Cookie{Name: cookieName, Value: "forged"}
	if w := c.get("/"); w.Code != http.StatusUnauthorized {
		t.Fatalf("forged cookie: %d", w.Code)
	}
}

func TestHostHeaderIsChecked(t *testing.T) {
	c, _ := signedIn(t)
	for _, h := range []string{"evil.example:8377", "127.0.0.1", "127.0.0.1:9999", "203.0.113.5:8377", "localhost.evil.example:8377", "pixy.localhost:9999", "pixy.localhost.evil.example:8377", "evil.pixy.localhost:8377", "-"} {
		for _, p := range []string{"/", "/static/app.css", "/login?t=x", "/status.json"} {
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
	c.cookie = nil
	pages["locked"] = c.get("/").Body.String()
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
		if strings.HasSuffix(name, ".html") || name == "/" || name == "/settings" || name == "locked" {
			if n := strings.Count(low, "<script"); n != strings.Count(low, "<script src=\"/static/") {
				t.Errorf("%s has an inline script", name)
			}
		}
	}
}

func TestStatusPageShowsStateAndCapabilities(t *testing.T) {
	c, b := signedIn(t)
	body := c.get("/").Body.String()
	for _, want := range []string{"Lens state", "idle", "EMEET PIXY", "328f:00c0", "parks after 10 seconds", "No changes yet"} {
		if !strings.Contains(body, want) {
			t.Errorf("status page lacks %q", want)
		}
	}
	if strings.Contains(body, "disabled") {
		t.Error("a control is disabled although everything is available")
	}

	b.mu.Lock()
	b.status.ControlChannel = "busy"
	b.mu.Unlock()
	body = c.get("/").Body.String()
	if strings.Count(body, "disabled") != 3 || !strings.Contains(body, "Quit EMEET STUDIO") {
		t.Errorf("busy channel: want privacy and the two framing buttons disabled with a reason; disabled count %d", strings.Count(body, "disabled"))
	}

	b.mu.Lock()
	b.status = ipc.Status{State: "disconnected", Camera: "unknown", ControlChannel: "unavailable"}
	b.mu.Unlock()
	body = c.get("/").Body.String()
	if !strings.Contains(body, "Connect the camera") || strings.Count(body, "disabled") != 14 {
		t.Errorf("no camera: want all 14 controls disabled, got %d", strings.Count(body, "disabled"))
	}

	b.mu.Lock()
	b.status = newBackend().status
	b.status.State, b.status.HardwarePrivacy = "hardware-privacy", true
	b.mu.Unlock()
	body = c.get("/").Body.String()
	if !strings.Contains(body, `value="privacy-off"`) || !strings.Contains(body, "Not available while Hardware Privacy Mode is on") {
		t.Error("privacy state not reflected in the controls")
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
	return url.Values{"csrf": {c.csrf()}, "automation": {"on"}, "smart_parking": {"on"},
		"park_timeout_seconds": {"30"}, "operating_tilt_degrees": {"5"}, "operating_pan_degrees": {"-10"}, "park_tilt_degrees": {"-88"}}
}

func TestSettingsAreValidatedAndSaved(t *testing.T) {
	c, b := signedIn(t)
	w := c.do(http.MethodPost, "/settings", settingsForm(c), opts{})
	if w.Code != http.StatusSeeOther || len(b.saved) != 1 {
		t.Fatalf("save: %d, saved %d", w.Code, len(b.saved))
	}
	got := b.saved[0]
	if !got.Automation || !got.SmartParking || got.AutoWake || got.WakeFromPrivacy || got.ParkTimeoutSeconds != 30 ||
		got.OperatingTilt != 5 || got.OperatingPan != -10 || got.ParkTiltDegrees != -88 || got.DashboardPort != config.DefaultDashboardPort {
		t.Fatalf("saved = %+v", got)
	}
	if !strings.Contains(c.get("/settings").Body.String(), "Settings saved.") {
		t.Fatal("no confirmation")
	}

	bad := map[string][2]string{
		"park tilt outside covered zone": {"park_tilt_degrees", "-40"},
		"operating tilt into park zone":  {"operating_tilt_degrees", "-89"},
		"huge pan":                       {"operating_pan_degrees", "9999"},
		"negative delay":                 {"park_timeout_seconds", "-7"},
		"not a number":                   {"park_timeout_seconds", "soon"},
		"overflow":                       {"operating_pan_degrees", "99999999999999999999"},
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

func TestLogoutEndsTheSession(t *testing.T) {
	c, _ := signedIn(t)
	w := c.do(http.MethodPost, "/logout", url.Values{"csrf": {c.csrf()}}, opts{})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("logout: %d", w.Code)
	}
	if w := c.get("/"); w.Code != http.StatusUnauthorized {
		t.Fatalf("old cookie still works: %d", w.Code)
	}
}

func TestOutstandingLinksAndSessionsAreCapped(t *testing.T) {
	c, _ := setup(t)
	for i := 0; i < maxTickets; i++ {
		if _, err := c.s.LoginURL(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.s.LoginURL(); err == nil {
		t.Fatal("no cap on unused sign-in links")
	}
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

func TestPreviewMovesTheLensWithoutSaving(t *testing.T) {
	c, b := signedIn(t)
	form := url.Values{"operating_pan_degrees": {"-12"}, "operating_tilt_degrees": {"8"}, "csrf": {c.csrf()}}
	w := c.do(http.MethodPost, "/preview", form, opts{})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	b.mu.Lock()
	got, saved := b.done, len(b.saved)
	b.mu.Unlock()
	if len(got) != 1 || got[0].Cmd != ipc.CmdMoveTo || *got[0].Pan != -12 || *got[0].Tilt != 8 {
		t.Fatalf("backend got %+v", got)
	}
	if saved != 0 {
		t.Fatal("a preview saved settings")
	}

	// Not a number: refused before it reaches the service.
	form.Set("operating_tilt_degrees", "up")
	if w := c.do(http.MethodPost, "/preview", form, opts{}); w.Code != http.StatusBadRequest {
		t.Fatalf("bad number: status %d", w.Code)
	}
	// The service refuses (parked, out of range): the reason is passed on.
	b.mu.Lock()
	b.fail = "the lens is parked"
	b.mu.Unlock()
	form.Set("operating_tilt_degrees", "8")
	w = c.do(http.MethodPost, "/preview", form, opts{})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "the lens is parked") {
		t.Fatalf("refusal: status %d body %s", w.Code, w.Body.String())
	}
	// Same protections as every other change.
	form.Del("csrf")
	if w := c.do(http.MethodPost, "/preview", form, opts{}); w.Code != http.StatusForbidden {
		t.Fatalf("no token: status %d", w.Code)
	}
	if w := c.get("/preview"); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: status %d", w.Code)
	}
}
