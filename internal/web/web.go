// Package web serves the local dashboard.
//
// Security model (see docs/security/threat-model.md):
//   - It listens on 127.0.0.1 only.
//   - Every request must carry a Host header naming this loopback address
//     and port. That stops DNS rebinding.
//   - It answers only requests whose peer is a loopback address.
//   - There is no sign-in. A browser gets a session cookie at its first
//     page; the cookie only carries the form token and the last message.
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
	"github.com/geekymahar/emeet-pixy-macos/internal/hotkey"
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
	"github.com/geekymahar/emeet-pixy-macos/internal/picture"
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
	sessionLife   = 365 * 24 * time.Hour
	maxSessions   = 8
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
	sessions map[string]*session // keyed by the hash of the cookie value
	// sessionFile, if set, keeps the session hashes and their expiry so a
	// browser stays signed in when the service restarts.
	sessionFile string
}

// hashToken is what is stored for a session cookie. The cookie value itself
// is never kept, so the file cannot be used to sign in.
func hashToken(v string) string {
	sum := sha256.Sum256([]byte("pixy-session:" + v))
	return hex.EncodeToString(sum[:])
}

// loadSessions reads the remembered sessions. A missing or damaged file
// only means every browser signs in again.
func (s *Server) loadSessions() {
	if s.sessionFile == "" {
		return
	}
	var stored map[string]int64
	if err := config.Load(s.sessionFile, &stored); err != nil {
		return
	}
	now := s.now()
	for h, exp := range stored {
		if t := time.Unix(exp, 0); len(h) == 64 && now.Before(t) && len(s.sessions) < maxSessions {
			s.sessions[h] = &session{expires: t}
		}
	}
}

// saveSessions writes the remembered sessions. The caller holds s.mu.
func (s *Server) saveSessions() {
	if s.sessionFile == "" {
		return
	}
	out := map[string]int64{}
	for h, v := range s.sessions {
		out[h] = v.expires.Unix()
	}
	_ = config.Save(s.sessionFile, out) // owner-only; on failure the session lasts until restart
}

// New prepares a dashboard for the given loopback port. sessionFile may be
// empty: sessions then last until the service stops.
func New(backend Backend, port int, sessionFile string) (*Server, error) {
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

		sessionFile: sessionFile,
	}
	s.loadSessions()
	for _, name := range []string{"status", "settings"} {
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

// URL is the address to open in a browser on this Mac.
func (s *Server) URL() string {
	return "http://" + net.JoinHostPort(friendlyHost, strconv.Itoa(s.port)) + "/"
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
	s.sessions[hashToken(id)] = &session{expires: now.Add(sessionLife)}
	s.saveSessions()
	return id, nil
}

// sessionID returns the key of a request's valid session, or "". The key
// is the hash of the cookie value.
func (s *Server) sessionID(r *http.Request) string {
	c, err := r.Cookie(cookieName)
	if err != nil || c.Value == "" {
		return ""
	}
	id := hashToken(c.Value)
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return ""
	}
	if s.now().After(sess.expires) {
		delete(s.sessions, id)
		s.saveSessions()
		return ""
	}
	return id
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
	// The page may ask the browser for the camera to show the live
	// picture. Nothing else is allowed, and no other site can embed us.
	h.Set("Permissions-Policy", "camera=(self), microphone=(), geolocation=(), display-capture=()")
	h.Set("Cache-Control", "no-store")

	// The listener is bound to 127.0.0.1, so only this Mac can connect.
	// This repeats the rule here in case the listener is ever changed.
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err != nil || !net.ParseIP(host).IsLoopback() {
		http.Error(w, "This dashboard answers this Mac only.", http.StatusForbidden)
		return
	}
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
	// There is no sign-in. A browser on this Mac gets a session at its
	// first page, which only carries the form token and the last message.
	id := s.sessionID(r)
	if id == "" && !post && (path == "/" || path == "/settings") {
		fresh, err := s.newSession()
		if err != nil {
			http.Error(w, "Could not start a session.", http.StatusInternalServerError)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name: cookieName, Value: fresh, Path: "/",
			MaxAge:   int(sessionLife / time.Second),
			HttpOnly: true, SameSite: http.SameSiteStrictMode,
		})
		id = hashToken(fresh)
	}
	if id == "" && post {
		http.Error(w, "Request refused: open the dashboard page first, then try again.", http.StatusForbidden)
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
	case path == "/picture" && !post: // the Picture page moved into every page
		http.Redirect(w, r, "/", http.StatusSeeOther)
	case path == "/hotkey" && post:
		s.setHotkey(w, r, id)
	case path == "/picture" && post:
		s.pictureSet(w, r, id)
	case path == "/settings" && !post:
		s.settingsPage(w, id, s.backend.Config(), "", http.StatusOK)
	case path == "/settings" && post:
		s.saveSettings(w, r, id)
	case path == "/action" && post:
		s.action(w, r, id)
	case path == "/" || path == "/settings" || path == "/picture" || path == "/status.json" || path == "/action" || path == "/hotkey":
		w.Header().Set("Allow", map[bool]string{true: "GET", false: "POST"}[post])
		http.Error(w, "Method not allowed.", http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) render(w http.ResponseWriter, page string, data map[string]any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.pages[page].ExecuteTemplate(w, "layout", data); err != nil {
		// Headers are sent; nothing more can be done for this response.
		return
	}
}

// base is what every page needs: the form token, the last message, and the
// camera panel that stays on screen beside the page.
func (s *Server) base(id, title, page string) map[string]any {
	flash, bad := s.takeFlash(id)
	st := s.backend.Status()
	c := s.backend.Config()
	d := map[string]any{
		"Title": title, "Page": page,
		"CSRF": s.csrf(id), "Flash": flash, "FlashBad": bad,
		"S": st, "C": c, "Sig": s.signature(),
		"Controls": s.pictureViews(), "Looks": lookViews(st), "Extras": extraViews(st),
		"CanPicture": st.Automation && st.DeviceConnected,
		"CanFeature": st.Automation && st.DeviceConnected && !st.HardwarePrivacy,
		"CanNudge":   st.Automation && st.DeviceConnected && !st.Parked && !st.HardwarePrivacy && st.Mode == "manual",
		"SavedPan":   panWords(c.OperatingPan), "SavedTilt": tiltWords(c.OperatingTilt),
		// The drawings: pan turns the top view clockwise for positive
		// values, tilt turns the side view upwards for positive values.
		"PanRot": st.PanDegrees, "TiltRot": -st.TiltDegrees,
		"PanWords": panWords(st.PanDegrees), "TiltWords": tiltWords(st.TiltDegrees),
		// The small map beside the arrows: where the lens is inside its travel.
		"PanMax": config.PanLimit, "TiltMin": config.OperatingTiltMin, "TiltMax": config.OperatingTiltMax,
	}
	// The badge on the picture says in a few words what the lens is doing.
	// "AI tracking" is the camera's own face tracking; this software only
	// switches it on and off.
	d["ShowPad"] = st.DeviceConnected && st.Mode == "manual"
	// The position that Save position updates: the one in use, if any.
	d["SelectedPos"] = ""
	for _, p := range st.Positions {
		if p.Active {
			d["SelectedPos"] = p.Name
			break
		}
	}
	badge, tone, note := "Camera not connected", "quiet", "Connect the camera to see and place the picture."
	switch {
	case !st.DeviceConnected:
	case st.Away && st.Parked:
		badge, note = "Lens down: Mac locked", "The lens went down because the Mac was locked or its screen slept."
	case st.Mode == "auto" && st.State == "active":
		badge, tone = "AI tracking on", "live"
		note = "The camera follows your face by itself. It does not report where the lens points, so there is no position to show and nothing to steer. Choose Manual to place the lens yourself."
	case st.Mode == "auto":
		badge, tone = "AI tracking ready", "quiet"
		note = "The camera follows your face as soon as the camera is on. It does not report where the lens points, so there is no position to show. Choose Manual to place the lens yourself."
	case st.Mode == "manual" && st.Parked:
		badge = "Manual: lens down"
		note = "The lens is down. It can be placed when it is up: turn the picture on, or choose Lens stays up."
	case st.Mode == "manual":
		badge, tone = "Manual: "+panWords(st.PanDegrees)+", "+tiltWords(st.TiltDegrees), "ok"
		note = "Each press of an arrow turns the lens 1 degree, the way you see it in the picture. Hold it to keep turning. Save position makes this the place the lens returns to."
	case st.Mode == "down":
		badge, note = "Lens down", "The arrows are off in Lens down mode."
	case st.Mode == "privacy":
		badge, note = "Privacy", "The arrows are off in Privacy mode."
	case st.Mode == "off":
		badge, note = "Off", "The arrows are off because the mode is Off. The picture settings are not sent to the camera either."
	}
	d["Badge"], d["BadgeTone"], d["CamNote"] = badge, tone, note+" The picture is shown by your browser only while this page is in front; it is not stored and does not leave this Mac. While it is on, the lens stays up."
	// The live picture starts a camera stream. In these modes a stream
	// would work against the mode, so the page does not start one.
	switch {
	case !st.DeviceConnected:
		d["PreviewWhy"] = "The camera is not connected."
	case st.Mode == "privacy":
		d["PreviewWhy"] = "No picture in Privacy mode. Starting the camera would end it."
	case st.Mode == "down":
		d["PreviewWhy"] = "No picture in Lens down mode. Starting the camera could raise the lens."
	}
	return d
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
	c := s.backend.Config()
	sum := sha256.Sum256(fmt.Appendf(data, "|%d|%d|%t|%d|%d", len(ev), last, c.MirrorPreview, c.OperatingPan, c.OperatingTilt))
	return hex.EncodeToString(sum[:8])
}

var stateNotes = map[string]string{
	"disconnected":     "No camera is connected.",
	"unknown":          "macOS does not say whether the camera is in use, so the lens is not moved automatically.",
	"idle":             "The camera is not in use and the lens is up.",
	"parking-pending":  "The camera is not in use. The lens parks after the delay.",
	"parking":          "The lens is moving down.",
	"parked":           "The lens points down at the desk and the microphone is on. It rises when an app starts the camera.",
	"waking":           "The lens is rising.",
	"active":           "An app is using the camera.",
	"hardware-privacy": "Hardware Privacy Mode is on. Automation does not change it.",
	"manual-override":  "You moved the lens yourself. Automation resumes when camera use changes.",
	"suspended":        "The Mac is asleep or waking up.",
	"error":            "A lens command failed several times. Press Try again.",
}

var stateTones = map[string]string{
	"disconnected": "quiet", "unknown": "warn", "suspended": "quiet",
	"hardware-privacy": "warn", "manual-override": "warn", "error": "bad",
}

// stateTitles say the lens state in plain words.
var stateTitles = map[string]string{
	"disconnected": "No camera", "unknown": "Not sure", "idle": "Lens up", "parking-pending": "Lens up",
	"parking": "Lens going down", "parked": "Lens down", "waking": "Lens rising", "active": "Camera in use",
	"hardware-privacy": "Privacy", "manual-override": "Moved by hand", "suspended": "Asleep", "error": "Something failed",
}

// modeView is one tile of the mode choice.
type modeView struct {
	Key, Name, What, Mic string
	On, Can              bool
}

var modeNames = map[string]string{"auto": "Automatic", "manual": "Manual", "down": "Lens down", "privacy": "Privacy", "off": "Off"}

func modeViews(st *ipc.Status) []modeView {
	channel := st.DeviceConnected && st.ControlChannel == "ok"
	list := []modeView{
		{Key: "auto", What: "Follows your face while an app uses the camera.", Mic: "Microphone on", Can: channel},
		{Key: "manual", What: "Holds your saved position while an app uses the camera.", Mic: "Microphone on", Can: channel},
		{Key: "down", What: "Lens points at the desk and stays there, also when an app starts the camera.", Mic: "Microphone on", Can: st.DeviceConnected},
		{Key: "privacy", What: "The camera’s own privacy mode. Lens covered, no picture for any app.", Mic: "Microphone muted", Can: channel},
		{Key: "off", What: "This software sends nothing. The camera follows its own rules.", Mic: "Microphone: the camera decides", Can: true},
	}
	for i := range list {
		list[i].Name = modeNames[list[i].Key]
		list[i].On = list[i].Key == st.Mode
	}
	return list
}

type eventView struct{ ISO, Clock, From, To string }

func (s *Server) statusPage(w http.ResponseWriter, id string) {
	st := s.backend.Status()
	d := s.base(id, "Status", "status")
	d["Note"] = stateNotes[st.State]
	d["Tone"] = stateTones[st.State]
	d["Headline"] = stateTitles[st.State]
	d["Modes"] = modeViews(st)
	d["ModeName"] = modeNames[st.Mode]
	d["Framing"] = st.Mode == "auto" || st.Mode == "manual"
	switch {
	case !st.DeviceConnected:
	case st.Mode == "off":
		d["Headline"] = "Off"
		d["Note"] = "This software is running but sends nothing to the camera, so the camera behaves as it does without it, including its own privacy mode."
		d["Tone"] = "quiet"
	case st.Mode == "privacy":
		d["Note"] = "The lens is covered, apps get no picture and the camera’s microphone is muted."
	case st.Mode == "down" && st.State == "parked":
		d["Note"] = "The lens points at the desk and stays there, also when an app starts the camera. The microphone is on. The lens may still see part of the desk."
	case st.Mode == "auto" && st.State == "active":
		d["Note"] = "An app is using the camera, and the camera follows your face."
	case st.Mode == "manual" && st.State == "active":
		d["Note"] = "An app is using the camera. The lens holds your saved position."
	case st.StayUp && st.LensHeld && st.State == "idle":
		d["Note"] = "No app uses the camera. The lens stays up because you chose that below."
	case st.LensHeld && st.State == "idle":
		d["Note"] = "An app is using the microphone, so the lens is up and ready. It goes down when the microphone is free."
	}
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
	if st.Mode == "privacy" && st.MicPresent {
		mic = "muted"
	}
	d["Mic"] = mic
	rule := "stays up"
	switch {
	case st.SmartParking && st.ParkTimeoutSeconds == config.NeverPark:
		rule = "never goes down by itself"
	case st.SmartParking && st.ParkTimeoutSeconds == 0:
		rule = "goes down at once"
	case st.SmartParking:
		rule = "goes down after " + delayLabel(st.ParkTimeoutSeconds)
	}
	d["ParkRule"] = rule
	d["Delay"] = "the delay set in Settings"
	if st.ParkTimeoutSeconds > 0 {
		d["Delay"] = delayLabel(st.ParkTimeoutSeconds)
	}
	on := st.Automation
	d["CanMove"] = on && st.DeviceConnected && !st.HardwarePrivacy
	d["CanMode"] = on && st.DeviceConnected && st.ControlChannel == "ok"
	d["CanStay"] = on && st.DeviceConnected
	var events []eventView
	for _, e := range s.backend.Events() {
		events = append(events, eventView{e.Time.Format(time.RFC3339), e.Time.Format("15:04:05"), e.From, e.To})
	}
	d["Events"] = events
	s.render(w, "status", d)
}

func flag(b bool) *bool { return &b }

var yes, no = flag(true), flag(false)

// extraView is one further camera setting on the page.
type extraView struct {
	Label, Help string
	Choices     []extraChoice
}

type extraChoice struct {
	Do, Label string
	On        bool
}

func extraViews(st *ipc.Status) []extraView {
	if st == nil {
		return nil
	}
	var out []extraView
	for _, d := range ipc.Extras {
		now, ok := st.Extras[d.Name]
		if !ok {
			continue // the camera did not answer for this one
		}
		v := extraView{Label: d.Label, Help: d.Help}
		for _, c := range d.Values {
			v.Choices = append(v.Choices, extraChoice{Do: "extra-" + d.Name + "-" + c.Name, Label: c.Label, On: c.V == now})
		}
		out = append(out, v)
	}
	return out
}

func init() {
	for _, d := range ipc.Extras {
		for _, c := range d.Values {
			val := c.V
			actions["extra-"+d.Name+"-"+c.Name] = struct {
				req  ipc.Request
				done string
			}{ipc.Request{Cmd: ipc.CmdExtra, Arg: d.Name, Value: &val}, d.Label + ": " + strings.ToLower(c.Label) + "."}
		}
	}
}

var actions = map[string]struct {
	req  ipc.Request
	done string
}{
	"gesture-on":             {ipc.Request{Cmd: ipc.CmdGesture, On: yes}, "Hand gestures on. The camera reacts to its own gestures."},
	"gesture-off":            {ipc.Request{Cmd: ipc.CmdGesture, On: no}, "Hand gestures off."},
	"audio-noise-cancelling": {ipc.Request{Cmd: ipc.CmdAudio, Arg: "noise-cancelling"}, "Microphone sound: noise cancelling."},
	"audio-live":             {ipc.Request{Cmd: ipc.CmdAudio, Arg: "live"}, "Microphone sound: live."},
	"audio-original":         {ipc.Request{Cmd: ipc.CmdAudio, Arg: "original"}, "Microphone sound: original, without processing."},
	"mode-auto":              {ipc.Request{Cmd: ipc.CmdMode, Arg: "auto"}, "Automatic mode. The camera follows your face when an app uses it."},
	"mode-manual":            {ipc.Request{Cmd: ipc.CmdMode, Arg: "manual"}, "Manual mode. The lens holds your saved position."},
	"mode-down":              {ipc.Request{Cmd: ipc.CmdMode, Arg: "down"}, "Lens down. It stays down until you choose another mode. The microphone stays on."},
	"mode-privacy":           {ipc.Request{Cmd: ipc.CmdMode, Arg: "privacy"}, "Privacy mode. The lens is covered and the camera’s microphone is muted. This can take a few seconds."},
	"mode-off":               {ipc.Request{Cmd: ipc.CmdMode, Arg: "off"}, "Off. Nothing is sent to the camera until you choose another mode."},
	"park":                   {ipc.Request{Cmd: ipc.CmdPark}, "Parking the lens."},
	"wake":                   {ipc.Request{Cmd: ipc.CmdWake}, "Raising the lens."},
	"privacy-on":             {ipc.Request{Cmd: ipc.CmdPrivacy, On: ptr(true)}, "Turning Hardware Privacy Mode on. This can take a few seconds."},
	"privacy-off":            {ipc.Request{Cmd: ipc.CmdPrivacy, On: ptr(false)}, "Turning Hardware Privacy Mode off. This can take a few seconds."},
	"automation-on":          {ipc.Request{Cmd: ipc.CmdAutomation, On: ptr(true)}, "PIXY control is on."},
	"automation-off":         {ipc.Request{Cmd: ipc.CmdAutomation, On: ptr(false)}, "PIXY control is off. The service sends nothing to the camera until you switch it on."},
	"framing-auto":           {ipc.Request{Cmd: ipc.CmdTracking, On: ptr(true)}, "Automatic framing on. The camera looks for your face when an app uses it."},
	"framing-manual":         {ipc.Request{Cmd: ipc.CmdTracking, On: ptr(false)}, "Manual framing on. The lens stays where you put it."},
	"move-left":              {ipc.Request{Cmd: ipc.CmdMove, Arg: "left"}, "Lens moved left."},
	"move-right":             {ipc.Request{Cmd: ipc.CmdMove, Arg: "right"}, "Lens moved right."},
	"move-up":                {ipc.Request{Cmd: ipc.CmdMove, Arg: "up"}, "Lens moved up."},
	"move-down":              {ipc.Request{Cmd: ipc.CmdMove, Arg: "down"}, "Lens moved down."},
	"move-center":            {ipc.Request{Cmd: ipc.CmdMove, Arg: "center"}, "Lens centred."},
	"save-position":          {ipc.Request{Cmd: ipc.CmdSavePos}, "Position saved. The lens returns here after a wake."},
	"brighter-on":            {ipc.Request{Cmd: ipc.CmdLook, Arg: "brighter", On: ptr(true)}, "Brighter picture on."},
	"brighter-off":           {ipc.Request{Cmd: ipc.CmdLook, Arg: "brighter", On: ptr(false)}, "Brighter picture off."},
	"studio-on":              {ipc.Request{Cmd: ipc.CmdLook, Arg: "studio", On: ptr(true)}, "Studio light on."},
	"studio-off":             {ipc.Request{Cmd: ipc.CmdLook, Arg: "studio", On: ptr(false)}, "Studio light off."},
	"soft-on":                {ipc.Request{Cmd: ipc.CmdLook, Arg: "soft", On: ptr(true)}, "Soften on."},
	"soft-off":               {ipc.Request{Cmd: ipc.CmdLook, Arg: "soft", On: ptr(false)}, "Soften off."},
	"vivid-on":               {ipc.Request{Cmd: ipc.CmdLook, Arg: "vivid", On: ptr(true)}, "Vivid on."},
	"vivid-off":              {ipc.Request{Cmd: ipc.CmdLook, Arg: "vivid", On: ptr(false)}, "Vivid off."},
	"lowlight-on":            {ipc.Request{Cmd: ipc.CmdLook, Arg: "lowlight", On: ptr(true)}, "Low light on."},
	"lowlight-off":           {ipc.Request{Cmd: ipc.CmdLook, Arg: "lowlight", On: ptr(false)}, "Low light off."},
	"stay-up-on":             {ipc.Request{Cmd: ipc.CmdStayUp, On: ptr(true)}, "Stay up is on. The lens stays up until you switch it off."},
	"stay-up-off":            {ipc.Request{Cmd: ipc.CmdStayUp, On: ptr(false)}, "Stay up is off. The lens parks again when nothing needs it."},
}

func ptr(b bool) *bool { return &b }

// back is the page a form was sent from, so that a control in the camera
// panel does not throw the user from Settings to Status.
func back(r *http.Request) string {
	if u, err := url.Parse(r.Referer()); err == nil && u.Path == "/settings" {
		return "/settings"
	}
	return "/"
}

func (s *Server) done(w http.ResponseWriter, r *http.Request, id string, resp ipc.Response, text, to string) {
	if resp.OK {
		s.setFlash(id, text, false)
	} else {
		s.setFlash(id, "Not done: "+resp.Error, true)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (s *Server) action(w http.ResponseWriter, r *http.Request, id string) {
	do := r.PostForm.Get("do")
	c := s.backend.Config()
	switch do {
	case "mirror-on", "mirror-off":
		c.MirrorPreview = do == "mirror-on"
		resp, text := ipc.Response{OK: true}, "The picture is mirrored. Apps still get the normal picture."
		if !c.MirrorPreview {
			text = "The picture is no longer mirrored."
		}
		if err := s.backend.SetConfig(c); err != nil {
			resp = ipc.Response{Error: err.Error()}
		}
		s.done(w, r, id, resp, text, back(r))
		return
	case "position-manual":
		name := strings.TrimSpace(r.PostForm.Get("name")) // empty: the saved position
		text := "Manual mode goes to the saved position."
		if name != "" {
			text = "Manual mode goes to " + name + "."
		}
		s.done(w, r, id, s.backend.Do(ipc.Request{Cmd: ipc.CmdPosManual, Arg: name}), text, back(r))
		return
	case "position-go", "position-save", "position-delete":
		name := strings.TrimSpace(r.PostForm.Get("name"))
		if !config.ValidPositionName(name) {
			s.done(w, r, id, ipc.Response{Error: "Give the position a name of 1 to 24 letters, digits, spaces or hyphens."}, "", back(r))
			return
		}
		text := map[string]string{
			"position-go":     "Position " + name + " chosen. The lens goes there in Manual mode, and starts there in Automatic.",
			"position-save":   "Position " + name + " saved. The lens returns here after a wake.",
			"position-delete": "Position " + name + " removed.",
		}[do]
		s.done(w, r, id, s.backend.Do(ipc.Request{Cmd: do, Arg: name}), text, back(r))
		return
	case "move-left", "move-right":
		// The arrows follow the picture on screen. Unmirrored, the picture
		// moves against the lens, so left and right are swapped; mirrored,
		// they match (owner's observation, verification session 13).
		if !c.MirrorPreview {
			do = map[string]string{"move-left": "move-right", "move-right": "move-left"}[do]
		}
	}
	a, ok := actions[do]
	if !ok {
		http.Error(w, "Unknown action.", http.StatusBadRequest)
		return
	}
	text := a.done
	if strings.HasPrefix(do, "move-") {
		text = "" // the picture shows it; a message for every press is noise
	}
	resp := s.backend.Do(a.req)
	// A held arrow asks for the short answer: no page to build between steps.
	if strings.HasPrefix(do, "move-") && r.Header.Get("X-Pixy-Quick") == "1" {
		out := map[string]any{"ok": resp.OK}
		if resp.OK {
			st := s.backend.Status()
			out["pan"], out["tilt"] = st.PanDegrees, st.TiltDegrees
		} else {
			out["error"] = resp.Error
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	if resp.OK && text == "" {
		http.Redirect(w, r, back(r), http.StatusSeeOther)
		return
	}
	s.done(w, r, id, resp, text, back(r))
}

// setHotkey stores the keyboard shortcut. The service checks that nothing
// else on this Mac uses the combination.
func (s *Server) setHotkey(w http.ResponseWriter, r *http.Request, id string) {
	text := strings.TrimSpace(r.PostForm.Get("combo"))
	done := "Keyboard shortcut removed."
	if r.PostForm.Has("clear") {
		text = ""
	}
	if text != "" {
		k, err := hotkey.Parse(text)
		if err != nil {
			s.done(w, r, id, ipc.Response{Error: err.Error() + "."}, "", "/settings")
			return
		}
		text, done = k.String(), "Keyboard shortcut set: "+k.Symbols()+"."
	}
	s.done(w, r, id, s.backend.Do(ipc.Request{Cmd: ipc.CmdHotkey, Arg: text}), done, "/settings")
}

// pictureView is one slider on the Picture page.
type pictureView struct {
	Name, Label, Help string
	Min, Max, Value   int32
	Default           int32
	Manual, Toggle    bool
	Reset             string   // text of the button that hands the control back
	Group             string   // the Adjust tab it belongs to: light, colour or lens
	Choices           []choice // named values, for a control that is a short list
}

type choice struct {
	Value int32
	Label string
	On    bool
}

var pictureLabels = map[string][2]string{
	"brightness":         {"Brightness", "How light the whole picture is."},
	"contrast":           {"Contrast", "The difference between light and dark areas."},
	"saturation":         {"Saturation", "How strong the colours are."},
	"sharpness":          {"Sharpness", "How hard the camera sharpens edges. Lower is softer on skin."},
	"backlight":          {"Backlight compensation", "Lifts your face when a window or lamp is behind you."},
	"zoom":               {"Zoom", "100 is no zoom. The camera zooms the picture for every app."},
	"focus-auto":         {"Auto focus", "The camera keeps the picture sharp by itself."},
	"focus":              {"Focus", "Set by hand. Moving it switches auto focus off."},
	"exposure-auto":      {"Auto exposure", "The camera chooses how long each frame gathers light."},
	"exposure":           {"Exposure", "Higher is brighter and blurs movement more. Moving it switches auto exposure off."},
	"gain":               {"Gain", "Brightens a dark room and adds noise. Moving it switches auto exposure off."},
	"white-balance-auto": {"Auto white balance", "The camera corrects the colour of the room light by itself."},
	"white-balance":      {"White balance", "Colour temperature in kelvin. Lower is bluer, higher is more orange. Moving it switches auto white balance off."},
	"hue":                {"Hue", "Shifts all colours."},
	"gamma":              {"Gamma", "Lifts or darkens the middle tones."},
	"flicker":            {"Flicker filter", "Match your mains frequency to remove flicker from room lights: 50 Hz in Europe, India and most of Asia, 60 Hz in the Americas."},
}

// pictureGroups sorts the controls into the tabs of the Adjust panel, so
// that a handful are on screen at a time instead of sixteen.
var pictureGroups = map[string]string{
	"brightness": "light", "contrast": "light", "backlight": "light", "exposure-auto": "light", "exposure": "light", "gain": "light", "flicker": "light",
	"saturation": "colour", "white-balance-auto": "colour", "white-balance": "colour", "hue": "colour", "gamma": "colour",
	"zoom": "lens", "focus-auto": "lens", "focus": "lens", "sharpness": "lens",
}

func (s *Server) pictureViews() []pictureView {
	var out []pictureView
	for _, c := range s.backend.Do(ipc.Request{Cmd: ipc.CmdPicture}).Picture {
		l := pictureLabels[c.Name]
		v := pictureView{Name: c.Name, Label: l[0], Help: l[1], Min: c.Min, Max: c.Max,
			Value: c.Target, Default: c.Default, Manual: c.Manual, Toggle: c.Max-c.Min == 1, Reset: "Auto"}
		id := picture.ID(c.Name)
		v.Group = pictureGroups[c.Name]
		if id > picture.Backlight && picture.Governor(id) == 0 {
			v.Reset = "Reset" // back to the camera's default; there is no look behind it
		}
		if c.Name == "flicker" {
			v.Toggle = false
			for i, name := range []string{"Off", "50 Hz", "60 Hz"} {
				if int32(i) < c.Min || int32(i) > c.Max {
					continue // this camera does not have it
				}
				v.Choices = append(v.Choices, choice{Value: int32(i), Label: name, On: c.Target == int32(i)})
			}
		}
		out = append(out, v)
	}
	return out
}

type lookView struct {
	Key, Label string
	On         bool
}

func lookViews(st *ipc.Status) []lookView {
	return []lookView{
		{"studio", "Studio light", st.StudioLight}, {"brighter", "Brighter", st.Brighter},
		{"lowlight", "Low light", st.LowLight}, {"vivid", "Vivid", st.Vivid}, {"soft", "Soften", st.Soften},
	}
}

// pictureSet handles the Picture page's sliders. One control per request:
// "set" and "value" set it by hand, "auto" (a control's name, or "all")
// hands it back to the looks.
func (s *Server) pictureSet(w http.ResponseWriter, r *http.Request, id string) {
	f := r.PostForm
	req := ipc.Request{Cmd: ipc.CmdPictureSet}
	done := "Picture updated."
	switch {
	case f.Get("auto") != "":
		req.Arg = f.Get("auto")
		done = "Back to automatic."
	default:
		req.Arg = f.Get("set")
		v, err := strconv.Atoi(strings.TrimSpace(f.Get("value")))
		if err != nil {
			http.Error(w, "The value must be a whole number.", http.StatusBadRequest)
			return
		}
		req.Value = &v
	}
	s.done(w, r, id, s.backend.Do(req), done, back(r))
}

func panWords(deg int) string {
	switch {
	case deg == 0:
		return "straight ahead"
	case deg > 0:
		return fmt.Sprintf("%d° right", deg)
	}
	return fmt.Sprintf("%d° left", -deg)
}

func tiltWords(deg int) string {
	switch {
	case deg == 0:
		return "level"
	case deg > 0:
		return fmt.Sprintf("%d° up", deg)
	}
	return fmt.Sprintf("%d° down", -deg)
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
	d["C"] = c // on a refused save: what the user typed
	if k, err := hotkey.Parse(c.Hotkey); err == nil {
		d["HotkeyShown"] = k.Symbols()
	}
	d["Error"] = problem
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
	// The mode (off, tracking, parking and waking) is chosen on the Status
	// page only, so that the two pages cannot contradict each other.
	c.RaiseOnMic = f.Has("raise_on_microphone")
	c.KeepMicOn = f.Has("keep_microphone_on")
	c.WakeFromPrivacy = f.Has("wake_from_privacy")
	c.ParkOnLock = f.Has("park_on_lock")
	c.MenuBar = f.Has("menu_bar")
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
