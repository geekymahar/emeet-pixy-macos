// Package web serves the local dashboard.
//
// Security model (see docs/security/threat-model.md):
//   - It listens on 127.0.0.1 only.
//   - Every request must carry a Host header naming this loopback address
//     and port. That stops DNS rebinding.
//   - Pages need a session cookie. A session starts from a one-time link
//     that only the owner can get, through the owner-only control socket
//     (pixyctl dashboard). Other users of the Mac cannot sign in.
//   - Anything that changes the camera or the settings is a POST with a
//     same-origin Origin header and a CSRF token. GET never changes them.
//   - The command set is fixed. There is no raw device access.
//   - Pages load only their own stylesheet and script; a strict Content
//     Security Policy forbids everything else.
package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/geekymahar/emeet-pixy-macos/internal/config"
	"github.com/geekymahar/emeet-pixy-macos/internal/ipc"
)

//go:embed static templates
var assets embed.FS

// Event is one state change shown in the trail.
type Event struct {
	Time     time.Time
	From, To string
}

// Backend is what the dashboard needs from the service.
type Backend interface {
	Status() *ipc.Status
	Do(ipc.Request) ipc.Response
	Config() config.Config
	SetConfig(config.Config) error
	Events() []Event // newest first
}

const (
	cookieName    = "pixy_session"
	sessionLife   = 12 * time.Hour
	ticketLife    = time.Minute
	maxSessions   = 8
	maxTickets    = 8
	maxBodyBytes  = 8 << 10
	contentPolicy = "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
	loopbackIPv4  = "127.0.0.1"
	// friendlyHost is a name for the same loopback address. Names ending in
	// .localhost resolve to this machine without any system change.
	friendlyHost   = "pixy.localhost"
	loopbackByName = "localhost"
)

type session struct {
	expires    time.Time
	flash      string
	flashBad   bool
	flashUntil time.Time
}

// flashLife is how long a confirmation stays on the page. It is a time and
// not "one page view" because the status page reloads itself when the state
// changes, which would otherwise swallow the message before it is read.
const flashLife = 6 * time.Second

// Server is the dashboard.
type Server struct {
	backend Backend
	port    int
	hosts   map[string]bool
	key     []byte
	pages   map[string]*template.Template
	static  http.Handler
	now     func() time.Time

	mu       sync.Mutex
	sessions map[string]*session
	tickets  map[string]time.Time
}

// New prepares a dashboard for the given loopback port.
func New(backend Backend, port int) (*Server, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	s := &Server{
		backend: backend,
		port:    port,
		hosts: map[string]bool{
			net.JoinHostPort(loopbackIPv4, strconv.Itoa(port)):   true,
			net.JoinHostPort(friendlyHost, strconv.Itoa(port)):   true,
			net.JoinHostPort(loopbackByName, strconv.Itoa(port)): true,
		},
		key:      key,
		pages:    map[string]*template.Template{},
		now:      time.Now,
		sessions: map[string]*session{},
		tickets:  map[string]time.Time{},
	}
	for _, name := range []string{"status", "settings", "locked"} {
		t, err := template.ParseFS(assets, "templates/layout.html", "templates/"+name+".html")
		if err != nil {
			return nil, err
		}
		s.pages[name] = t
	}
	sub, err := fs.Sub(assets, "static")
	if err != nil {
		return nil, err
	}
	s.static = http.StripPrefix("/static/", http.FileServer(http.FS(sub)))
	return s, nil
}

// Addr is the only address the dashboard listens on.
func (s *Server) Addr() string { return net.JoinHostPort(loopbackIPv4, strconv.Itoa(s.port)) }

// Serve listens until ctx ends. It returns at once with an error if the
// port cannot be bound.
func (s *Server) Serve(ctx context.Context, log *slog.Logger) error {
	l, err := net.Listen("tcp4", s.Addr())
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelDebug),
	}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	go func() {
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Warn("dashboard stopped", "error", err.Error())
		}
	}()
	return nil
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// LoginURL returns a link that signs a browser in once. Only callers that
// already proved they are the owner (the control socket) may get one.
func (s *Server) LoginURL() (string, error) {
	t, err := randomToken()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, exp := range s.tickets {
		if now.After(exp) {
			delete(s.tickets, k)
		}
	}
	if len(s.tickets) >= maxTickets {
		return "", errors.New("too many unused sign-in links; wait a minute")
	}
	s.tickets[t] = now.Add(ticketLife)
	return "http://" + net.JoinHostPort(friendlyHost, strconv.Itoa(s.port)) + "/login?t=" + t, nil
}

func (s *Server) redeem(ticket string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.tickets[ticket]
	if !ok {
		return false
	}
	delete(s.tickets, ticket) // one use, whether or not it is still valid
	return s.now().Before(exp)
}

func (s *Server) newSession() (string, error) {
	id, err := randomToken()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var oldest string
	for k, v := range s.sessions {
		if now.After(v.expires) {
			delete(s.sessions, k)
			continue
		}
		if oldest == "" || v.expires.Before(s.sessions[oldest].expires) {
			oldest = k
		}
	}
	if len(s.sessions) >= maxSessions {
		delete(s.sessions, oldest)
	}
	s.sessions[id] = &session{expires: now.Add(sessionLife)}
	return id, nil
}

// sessionID returns the valid session of a request, or "".
func (s *Server) sessionID(r *http.Request) string {
	c, err := r.Cookie(cookieName)
	if err != nil || c.Value == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[c.Value]
	if !ok {
		return ""
	}
	if s.now().After(sess.expires) {
		delete(s.sessions, c.Value)
		return ""
	}
	return c.Value
}

func (s *Server) csrf(id string) string {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte("csrf:" + id))
	return hex.EncodeToString(m.Sum(nil))
}

func (s *Server) setFlash(id, text string, bad bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.sessions[id]; ok {
		sess.flash, sess.flashBad, sess.flashUntil = text, bad, s.now().Add(flashLife)
	}
}

func (s *Server) takeFlash(id string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return "", false
	}
	if s.now().After(sess.flashUntil) {
		sess.flash, sess.flashBad = "", false
	}
	text, bad := sess.flash, sess.flashBad
	return text, bad
}

// sameOrigin reports whether a state-changing request comes from one of our
// own pages. A request with neither Origin nor Referer is refused.
func sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return false
	}
	want := "http://" + r.Host
	if origin := r.Header.Get("Origin"); origin != "" {
		return origin == want
	}
	ref, err := url.Parse(r.Header.Get("Referer"))
	if err != nil || ref.Host == "" {
		return false
	}
	return ref.Scheme+"://"+ref.Host == want
}

// ServeHTTP applies the checks that hold for every request, then routes.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", contentPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	// same-origin, not no-referrer: with no-referrer a browser sends
	// "Origin: null" on our own form posts and the origin check refuses them.
	// Nothing is sent to other sites either way.
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")

	if !s.hosts[r.Host] {
		http.Error(w, "This address is not served.", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		h.Set("Allow", "GET, POST")
		http.Error(w, "Method not allowed.", http.StatusMethodNotAllowed)
		return
	}
	post := r.Method == http.MethodPost
	if post && !sameOrigin(r) {
		http.Error(w, "Request refused: it did not come from this dashboard.", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)

	path := r.URL.Path
	if strings.HasPrefix(path, "/static/") {
		if post {
			http.Error(w, "Method not allowed.", http.StatusMethodNotAllowed)
			return
		}
		s.static.ServeHTTP(w, r)
		return
	}
	if path == "/login" && !post {
		s.login(w, r)
		return
	}

	id := s.sessionID(r)
	if id == "" {
		if path == "/status.json" || post {
			http.Error(w, "Sign in with: pixyctl dashboard", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		s.render(w, "locked", map[string]any{"Title": "Sign in", "Page": "locked"})
		return
	}
	if post {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Request too large or malformed.", http.StatusBadRequest)
			return
		}
		got := r.PostForm.Get("csrf")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.csrf(id))) != 1 {
			http.Error(w, "Request refused: the form token is missing or wrong. Reload the page.", http.StatusForbidden)
			return
		}
	}

	switch {
	case path == "/" && !post:
		s.statusPage(w, id)
	case path == "/status.json" && !post:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"sig": s.signature()})
	case path == "/settings" && !post:
		s.settingsPage(w, id, s.backend.Config(), "", http.StatusOK)
	case path == "/settings" && post:
		s.saveSettings(w, r, id)
	case path == "/action" && post:
		s.action(w, r, id)
	case path == "/preview" && post:
		s.preview(w, r)
	case path == "/logout" && post:
		s.mu.Lock()
		delete(s.sessions, id)
		s.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		http.Redirect(w, r, "/", http.StatusSeeOther)
	case path == "/" || path == "/settings" || path == "/status.json" || path == "/action" || path == "/preview" || path == "/logout":
		w.Header().Set("Allow", map[bool]string{true: "GET", false: "POST"}[post])
		http.Error(w, "Method not allowed.", http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.redeem(r.URL.Query().Get("t")) {
		w.WriteHeader(http.StatusUnauthorized)
		s.render(w, "locked", map[string]any{"Title": "Sign in", "Page": "locked",
			"Flash": "That sign-in link was already used or has expired.", "FlashBad": true})
		return
	}
	id, err := s.newSession()
	if err != nil {
		http.Error(w, "Could not start a session.", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: id, Path: "/",
		MaxAge:   int(sessionLife / time.Second),
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	// The redirect takes the one-time token out of the address bar and history entry.
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) render(w http.ResponseWriter, page string, data map[string]any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.pages[page].ExecuteTemplate(w, "layout", data); err != nil {
		// Headers are sent; nothing more can be done for this response.
		return
	}
}

func (s *Server) base(id, title, page string) map[string]any {
	flash, bad := s.takeFlash(id)
	return map[string]any{
		"Title": title, "Page": page, "SignedIn": true,
		"CSRF": s.csrf(id), "Flash": flash, "FlashBad": bad,
	}
}

// signature changes whenever the status page would look different.
func (s *Server) signature() string {
	st := s.backend.Status()
	ev := s.backend.Events()
	var last int64
	if len(ev) > 0 {
		last = ev[0].Time.UnixNano()
	}
	data, _ := json.Marshal(st)
	sum := sha256.Sum256(fmt.Appendf(data, "|%d|%d", len(ev), last))
	return hex.EncodeToString(sum[:8])
}

var stateNotes = map[string]string{
	"disconnected":     "No camera is connected.",
	"unknown":          "macOS does not say whether the camera is in use, so the lens is not moved automatically.",
	"idle":             "The camera is not in use and the lens is up.",
	"parking-pending":  "The camera is not in use. The lens parks after the delay.",
	"parking":          "The lens is moving down.",
	"parked":           "The lens faces down. It rises when an app starts the camera.",
	"waking":           "The lens is rising.",
	"active":           "An app is using the camera.",
	"hardware-privacy": "Hardware Privacy Mode is on. Automation does not change it.",
	"manual-override":  "You moved the lens yourself. Automation resumes when camera use changes.",
	"suspended":        "The Mac is asleep or waking up.",
	"error":            "A command failed several times. Press Park or Wake to try again.",
}

var stateTones = map[string]string{
	"disconnected": "quiet", "unknown": "warn", "suspended": "quiet",
	"hardware-privacy": "warn", "manual-override": "warn", "error": "bad",
}

type eventView struct{ ISO, Clock, From, To string }

func (s *Server) statusPage(w http.ResponseWriter, id string) {
	st := s.backend.Status()
	d := s.base(id, "Status", "status")
	d["AutoRefresh"] = true
	d["Sig"] = s.signature()
	d["S"] = st
	d["Note"] = stateNotes[st.State]
	d["Tone"] = stateTones[st.State]
	d["Model"] = st.Model
	if st.Model == "" {
		d["Model"] = "unknown model"
	}
	d["InUse"] = map[string]string{"in-use": "yes", "idle": "no"}[st.Camera]
	if d["InUse"] == "" {
		d["InUse"] = "unknown"
	}
	mic := "not present"
	if st.MicPresent {
		mic = "available"
		if st.MicInUse {
			mic = "available, in use"
		}
	}
	d["Mic"] = mic
	rule := "parking is off"
	switch {
	case st.SmartParking && st.ParkTimeoutSeconds == config.NeverPark:
		rule = "never parks by itself"
	case st.SmartParking && st.ParkTimeoutSeconds == 0:
		rule = "parks at once when unused"
	case st.SmartParking:
		rule = "parks after " + delayLabel(st.ParkTimeoutSeconds)
	}
	d["ParkRule"] = rule
	d["CanMove"] = st.DeviceConnected && !st.HardwarePrivacy
	d["CanMode"] = st.DeviceConnected && st.ControlChannel == "ok"
	d["CanNudge"] = st.DeviceConnected && !st.Parked && !st.HardwarePrivacy
	var events []eventView
	for _, e := range s.backend.Events() {
		events = append(events, eventView{e.Time.Format(time.RFC3339), e.Time.Format("15:04:05"), e.From, e.To})
	}
	d["Events"] = events
	s.render(w, "status", d)
}

var actions = map[string]struct {
	req  ipc.Request
	done string
}{
	"park":           {ipc.Request{Cmd: ipc.CmdPark}, "Parking the lens."},
	"wake":           {ipc.Request{Cmd: ipc.CmdWake}, "Raising the lens."},
	"privacy-on":     {ipc.Request{Cmd: ipc.CmdPrivacy, On: ptr(true)}, "Turning Hardware Privacy Mode on. This can take a few seconds."},
	"privacy-off":    {ipc.Request{Cmd: ipc.CmdPrivacy, On: ptr(false)}, "Turning Hardware Privacy Mode off. This can take a few seconds."},
	"automation-on":  {ipc.Request{Cmd: ipc.CmdAutomation, On: ptr(true)}, "Automation resumed."},
	"automation-off": {ipc.Request{Cmd: ipc.CmdAutomation, On: ptr(false)}, "Automation paused."},
	"framing-auto":   {ipc.Request{Cmd: ipc.CmdTracking, On: ptr(true)}, "Automatic framing on. The camera looks for your face when an app uses it."},
	"framing-manual": {ipc.Request{Cmd: ipc.CmdTracking, On: ptr(false)}, "Manual framing on. The lens stays where you put it."},
	"move-left":      {ipc.Request{Cmd: ipc.CmdMove, Arg: "left"}, "Lens moved left."},
	"move-right":     {ipc.Request{Cmd: ipc.CmdMove, Arg: "right"}, "Lens moved right."},
	"move-up":        {ipc.Request{Cmd: ipc.CmdMove, Arg: "up"}, "Lens moved up."},
	"move-down":      {ipc.Request{Cmd: ipc.CmdMove, Arg: "down"}, "Lens moved down."},
	"move-center":    {ipc.Request{Cmd: ipc.CmdMove, Arg: "center"}, "Lens centred."},
	"save-position":  {ipc.Request{Cmd: ipc.CmdSavePos}, "Position saved. The lens returns here after a wake."},
	"brighter-on":    {ipc.Request{Cmd: ipc.CmdLook, Arg: "brighter", On: ptr(true)}, "Brighter picture on."},
	"brighter-off":   {ipc.Request{Cmd: ipc.CmdLook, Arg: "brighter", On: ptr(false)}, "Brighter picture off."},
	"studio-on":      {ipc.Request{Cmd: ipc.CmdLook, Arg: "studio", On: ptr(true)}, "Studio light on."},
	"studio-off":     {ipc.Request{Cmd: ipc.CmdLook, Arg: "studio", On: ptr(false)}, "Studio light off."},
	"soft-on":        {ipc.Request{Cmd: ipc.CmdLook, Arg: "soft", On: ptr(true)}, "Soften on."},
	"soft-off":       {ipc.Request{Cmd: ipc.CmdLook, Arg: "soft", On: ptr(false)}, "Soften off."},
}

func ptr(b bool) *bool { return &b }

func (s *Server) action(w http.ResponseWriter, r *http.Request, id string) {
	a, ok := actions[r.PostForm.Get("do")]
	if !ok {
		http.Error(w, "Unknown action.", http.StatusBadRequest)
		return
	}
	if resp := s.backend.Do(a.req); resp.OK {
		s.setFlash(id, a.done, false)
	} else {
		s.setFlash(id, "Not done: "+resp.Error, true)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// preview points the lens at the operating position being edited on the
// settings page, so the user can see what the numbers mean before saving.
// Nothing is stored. The answer is a short JSON message for the page script.
func (s *Server) preview(w http.ResponseWriter, r *http.Request) {
	pan, errP := strconv.Atoi(strings.TrimSpace(r.PostForm.Get("operating_pan_degrees")))
	tilt, errT := strconv.Atoi(strings.TrimSpace(r.PostForm.Get("operating_tilt_degrees")))
	w.Header().Set("Content-Type", "application/json")
	out := map[string]any{"ok": false}
	switch {
	case errP != nil || errT != nil:
		w.WriteHeader(http.StatusBadRequest)
		out["message"] = "Pan and tilt must be whole numbers."
	default:
		if resp := s.backend.Do(ipc.Request{Cmd: ipc.CmdMoveTo, Pan: &pan, Tilt: &tilt}); resp.OK {
			out["ok"] = true
			msg := fmt.Sprintf("Lens moved to pan %d, tilt %d. Not saved yet.", pan, tilt)
			if st := s.backend.Status(); st != nil && st.Tracking && st.Camera == "in-use" {
				msg += " Tracking is paused while you adjust; it comes back when you save, or after 2 minutes."
			}
			out["message"] = msg
		} else {
			w.WriteHeader(http.StatusConflict)
			out["message"] = "Lens not moved: " + resp.Error + "."
		}
	}
	_ = json.NewEncoder(w).Encode(out)
}

type delayOption struct {
	Value    int
	Label    string
	Selected bool
}

func delayLabel(sec int) string {
	switch {
	case sec == config.NeverPark:
		return "Never"
	case sec == 0:
		return "At once"
	case sec < 60:
		return fmt.Sprintf("%d seconds", sec)
	case sec == 60:
		return "1 minute"
	case sec%60 == 0:
		return fmt.Sprintf("%d minutes", sec/60)
	}
	return fmt.Sprintf("%d seconds", sec)
}

func (s *Server) settingsPage(w http.ResponseWriter, id string, c config.Config, problem string, code int) {
	d := s.base(id, "Settings", "settings")
	d["C"] = c
	d["Error"] = problem
	d["L"] = map[string]int{
		"OperatingTiltMin": config.OperatingTiltMin, "OperatingTiltMax": config.OperatingTiltMax,
		"PanLimit": config.PanLimit, "ParkTiltMin": config.ParkTiltMin, "ParkTiltMax": config.ParkTiltMax,
	}
	choices := []int{0, 5, 10, 30, 60, 300, 900, config.NeverPark}
	found := false
	var delays []delayOption
	for _, v := range choices {
		sel := v == c.ParkTimeoutSeconds
		found = found || sel
		delays = append(delays, delayOption{v, delayLabel(v), sel})
	}
	if !found { // a value set by hand in the settings file
		delays = append(delays, delayOption{c.ParkTimeoutSeconds, delayLabel(c.ParkTimeoutSeconds), true})
	}
	d["Delays"] = delays
	w.WriteHeader(code)
	s.render(w, "settings", d)
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request, id string) {
	f := r.PostForm
	c := s.backend.Config() // keeps what the form does not show (the dashboard port)
	c.Automation = f.Has("automation")
	c.SmartParking = f.Has("smart_parking")
	c.AutoWake = f.Has("auto_wake")
	c.RestorePosition = f.Has("restore_position")
	c.TrackingOnWake = f.Has("tracking_on_wake")
	c.WakeFromPrivacy = f.Has("wake_from_privacy")
	var problem string
	num := func(name string, into *int) {
		v, err := strconv.Atoi(strings.TrimSpace(f.Get(name)))
		if err != nil && problem == "" {
			problem = strings.ReplaceAll(name, "_", " ") + " must be a whole number."
			return
		}
		*into = v
	}
	num("park_timeout_seconds", &c.ParkTimeoutSeconds)
	num("operating_tilt_degrees", &c.OperatingTilt)
	num("operating_pan_degrees", &c.OperatingPan)
	num("park_tilt_degrees", &c.ParkTiltDegrees)
	if problem == "" {
		if err := c.Validate(); err != nil {
			problem = strings.ReplaceAll(err.Error(), "_", " ") + "."
		}
	}
	if problem != "" {
		s.settingsPage(w, id, c, problem, http.StatusUnprocessableEntity)
		return
	}
	if err := s.backend.SetConfig(c); err != nil {
		s.setFlash(id, err.Error(), true)
	} else {
		s.setFlash(id, "Settings saved.", false)
	}
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}
