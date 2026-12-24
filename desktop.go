package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"mime"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const defaultConfig = `hl.config({
    misc = { disable_hyprland_logo = true, disable_watchdog_warning = true, background_color = "rgb(1f1f23)" },
    animations = { enabled = false },
})
hl.monitor({ output = "", mode = "preferred", position = "auto", scale = 1 })
`

type Options struct {
	Config, Size string
	Env          []string
}

type Desktop struct{ name, dir string }

type state struct {
	PID                      int
	Display, Signature, DBus string
}

type Window struct {
	Class string `json:"class"`
	Title string `json:"title"`
	At    [2]int `json:"at"`
	Size  [2]int `json:"size"`
}

func (w Window) String() string {
	return fmt.Sprintf("%s\t%s\t%d,%d %dx%d", w.Class, w.Title, w.At[0], w.At[1], w.Size[0], w.Size[1])
}

var notWord = regexp.MustCompile(`\W`)

func runtimeDir() string {
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return d
	}
	return fmt.Sprintf("/run/user/%d", os.Getuid())
}

func newDesktop(name string) *Desktop {
	name = notWord.ReplaceAllString(name, "-")
	return &Desktop{name, filepath.Join(runtimeDir(), "hyprghost", name)}
}

func openDesktops() (names []string) {
	files, _ := filepath.Glob(filepath.Join(runtimeDir(), "hyprghost", "*", "state.json"))
	for _, f := range files {
		d := newDesktop(filepath.Base(filepath.Dir(f)))
		if _, err := d.state(); err == nil {
			names = append(names, d.name)
		}
	}
	return names
}

// --- state and environment ---

func (s state) vars() []string {
	return []string{
		"WAYLAND_DISPLAY=" + s.Display,
		"HYPRLAND_INSTANCE_SIGNATURE=" + s.Signature,
		"DBUS_SESSION_BUS_ADDRESS=" + s.DBus,
		"HYPRGHOST_PID=" + strconv.Itoa(s.PID),
	}
}

func alive(pid int) bool {
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	return bytes.Contains(b, []byte("Hyprland"))
}

func (d *Desktop) state() (state, error) {
	var s state
	b, err := os.ReadFile(filepath.Join(d.dir, "state.json"))
	if err != nil || json.Unmarshal(b, &s) != nil || !alive(s.PID) {
		return s, errors.New("no desktop is open; start with: hyprghost open")
	}
	return s, nil
}

// setEnv returns env with the given K=V in place of any older values.
func setEnv(env []string, kvs ...string) []string {
	out := slices.DeleteFunc(slices.Clone(env), func(e string) bool {
		return slices.ContainsFunc(kvs, func(kv string) bool {
			return strings.HasPrefix(e, kv[:strings.Index(kv, "=")+1])
		})
	})
	return append(out, kvs...)
}

func (d *Desktop) env() ([]string, error) {
	s, err := d.state()
	if err != nil {
		return nil, err
	}
	// Without DISPLAY: an X11 program would open on the user's screen.
	env := slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, "DISPLAY=") })
	return setEnv(env, s.vars()...), nil
}

func lookPath(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s not found", name)
	}
	return filepath.Abs(p)
}

// output runs a helper program and returns its stdout. A nil env is the user's own session.
func output(env []string, stdin []byte, name string, args ...string) ([]byte, error) {
	if _, err := lookPath(name); err != nil {
		return nil, err
	}
	c := exec.Command(name, args...)
	c.Env = env
	if stdin != nil {
		c.Stdin = bytes.NewReader(stdin)
	}
	var out, errs bytes.Buffer
	c.Stdout, c.Stderr = &out, &errs
	c.WaitDelay = time.Second
	if err := c.Start(); err != nil {
		return nil, err
	}
	timer := time.AfterFunc(60*time.Second, func() { c.Process.Kill() })
	defer timer.Stop()
	if err := c.Wait(); err != nil {
		return nil, fmt.Errorf("%s: %s", name, strings.TrimSpace(errs.String()+" "+out.String()))
	}
	return out.Bytes(), nil
}

// inside runs a helper program in the hidden desktop.
func (d *Desktop) inside(stdin []byte, name string, args ...string) ([]byte, error) {
	env, err := d.env()
	if err != nil {
		return nil, err
	}
	return output(env, stdin, name, args...)
}

// --- quoting ---

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func luaQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(" /._-=:", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, `\%03d`, c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// luaCall("focus", "workspace", "2") → hl.dsp.focus({ workspace = "2" })
func luaCall(fn string, kvs ...any) string {
	var fields []string
	for i := 0; i < len(kvs); i += 2 {
		v := fmt.Sprint(kvs[i+1])
		if s, ok := kvs[i+1].(string); ok {
			v = luaQuote(s)
		}
		fields = append(fields, fmt.Sprintf("%s = %s", kvs[i], v))
	}
	if fields == nil {
		return "hl.dsp." + fn + "()"
	}
	return "hl.dsp." + fn + "({ " + strings.Join(fields, ", ") + " })"
}

// --- open, show, close ---

var sizeRE = regexp.MustCompile(`^(\d{2,5})x(\d{2,5})$`)

// display is not a real X11 display. The accessibility bus names its socket after it:
// with the user's DISPLAY it would replace, and then delete, the socket of their session.
func (d *Desktop) display() string { return "hyprghost-" + d.name }

func (d *Desktop) special() string { return "ghost-" + d.name }

func (d *Desktop) Open(o Options) error {
	if _, err := d.state(); err == nil {
		return errors.New("already open (hyprghost close)")
	}
	if os.Getenv("HYPRLAND_INSTANCE_SIGNATURE") == "" {
		return errors.New("not inside a Hyprland session")
	}
	for _, p := range []string{"Hyprland", "hyprctl", "dbus-run-session", "grim", "wtype"} {
		if _, err := lookPath(p); err != nil {
			return err
		}
	}
	size := sizeRE.FindStringSubmatch(o.Size)
	if size == nil {
		return errors.New("size must be WIDTHxHEIGHT")
	}
	d.cleanup()
	if err := os.MkdirAll(d.dir, 0o700); err != nil {
		return err
	}
	config := filepath.Join(d.dir, "hyprland.lua")
	if o.Config == "" {
		if err := os.WriteFile(config, []byte(defaultConfig), 0o600); err != nil {
			return err
		}
	} else {
		var err error
		if config, err = filepath.Abs(o.Config); err != nil {
			return err
		}
		if _, err := os.Stat(config); err != nil {
			return err
		}
	}
	extra := ""
	for _, kv := range o.Env {
		if !strings.Contains(kv, "=") {
			return fmt.Errorf("--env needs K=V, not %q", kv)
		}
		extra += shQuote(kv) + " "
	}

	// The shell writes its PID and D-Bus address, then becomes Hyprland.
	born := filepath.Join(d.dir, "born")
	inner := fmt.Sprintf(`echo "$$ $DBUS_SESSION_BUS_ADDRESS" >%s; exec Hyprland --config %s >%s 2>&1`,
		shQuote(born), shQuote(config), shQuote(filepath.Join(d.dir, "hyprland.log")))
	script := filepath.Join(d.dir, "open.sh")
	if err := os.WriteFile(script, fmt.Appendf(nil, "#!/bin/sh\nunset HYPRLAND_INSTANCE_SIGNATURE\nexec env DISPLAY=:%s %sdbus-run-session sh -c %s\n",
		d.display(), extra, shQuote(inner)), 0o700); err != nil {
		return err
	}
	if _, err := output(nil, nil, "hyprctl", "dispatch", fmt.Sprintf(
		"hl.dsp.exec_cmd(%s, { workspace = %s, float = true, size = '%s %s', render_unfocused = true })",
		luaQuote(shQuote(script)), luaQuote("special:"+d.special()+" silent"), size[1], size[2])); err != nil {
		return err
	}
	for range 75 {
		time.Sleep(200 * time.Millisecond)
		b, _ := os.ReadFile(born)
		pid, bus, ok := strings.Cut(strings.TrimSpace(string(b)), " ")
		if !ok {
			continue
		}
		locks, _ := filepath.Glob(filepath.Join(runtimeDir(), "hypr", "*", "hyprland.lock"))
		for _, lock := range locks {
			b, _ := os.ReadFile(lock)
			f := strings.Fields(string(b)) // PID and Wayland socket
			if len(f) < 2 || f[0] != pid {
				continue
			}
			s := state{Display: f[1], Signature: filepath.Base(filepath.Dir(lock)), DBus: bus}
			s.PID, _ = strconv.Atoi(pid)
			if out, err := output(setEnv(os.Environ(), s.vars()...), nil, "hyprctl", "monitors", "-j"); err == nil && bytes.Contains(out, []byte(`"width"`)) {
				b, _ := json.Marshal(s)
				return os.WriteFile(filepath.Join(d.dir, "state.json"), b, 0o600)
			}
		}
	}
	return fmt.Errorf("it did not start; see %s", filepath.Join(d.dir, "hyprland.log"))
}

func (d *Desktop) Show() error {
	if _, err := d.state(); err != nil {
		return err
	}
	_, err := output(nil, nil, "hyprctl", "dispatch", "hl.dsp.workspace.toggle_special("+luaQuote(d.special())+")")
	return err
}

func (d *Desktop) Close() error {
	s, err := d.state()
	if err != nil {
		d.cleanup()
		return nil
	}
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		syscall.Kill(s.PID, sig)
		for i := 0; i < 25 && alive(s.PID); i++ {
			time.Sleep(200 * time.Millisecond)
		}
	}
	if alive(s.PID) {
		return fmt.Errorf("Hyprland (pid %d) did not exit", s.PID)
	}
	killInside(s)
	d.cleanup()
	return nil
}

// killInside ends what was started inside and does not depend on Wayland.
func killInside(s state) {
	mark := []byte("HYPRLAND_INSTANCE_SIGNATURE=" + s.Signature + "\x00")
	mine := map[int]bool{}
	for pid := os.Getpid(); pid > 1 && !mine[pid]; { // this process and its parents
		mine[pid] = true
		b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		f := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))
		if len(f) < 2 {
			break
		}
		pid, _ = strconv.Atoi(f[1])
	}
	envs, _ := filepath.Glob("/proc/[0-9]*/environ")
	for _, f := range envs {
		pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(f)))
		if b, err := os.ReadFile(f); err == nil && !mine[pid] && bytes.Contains(append(b, 0), mark) {
			syscall.Kill(pid, syscall.SIGTERM)
		}
	}
}

// cleanup removes what hyprghost wrote; screenshots stay.
func (d *Desktop) cleanup() {
	for _, f := range []string{"state.json", "born", "open.sh", "hyprland.lua", "hyprland.log", "programs.log", "bin/hyprctl", "bin"} {
		os.Remove(filepath.Join(d.dir, f))
	}
	os.Remove(filepath.Join(runtimeDir(), "at-spi", "bus_"+d.display()))
	os.Remove(d.dir) // only when empty
}

// --- programs and windows ---

func (d *Desktop) Run(args []string) error {
	env, err := d.env()
	if err != nil {
		return err
	}
	path, err := lookPath(args[0])
	if err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(d.dir, "programs.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	c := &exec.Cmd{Path: path, Args: args}
	c.Env, c.Stdout, c.Stderr = env, log, log
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return err
	}
	go c.Wait() // no zombies while the MCP server lives
	return nil
}

func (d *Desktop) Windows() ([]Window, error) {
	out, err := d.inside(nil, "hyprctl", "clients", "-j")
	if err != nil {
		return nil, err
	}
	ws := []Window{}
	return ws, json.Unmarshal(out, &ws)
}

func (d *Desktop) Wait(text string, limit time.Duration) (Window, error) {
	text = strings.ToLower(text)
	for end := time.Now().Add(limit); ; time.Sleep(100 * time.Millisecond) {
		ws, err := d.Windows()
		if err != nil {
			return Window{}, err
		}
		for _, w := range ws {
			if strings.Contains(strings.ToLower(w.Class+"\n"+w.Title), text) {
				return w, nil
			}
		}
		if time.Now().After(end) {
			return Window{}, fmt.Errorf("no window with %q after %s", text, limit)
		}
	}
}

var regionRE = regexp.MustCompile(`^\d+,\d+ \d+x\d+$`)

func (d *Desktop) Shot(region string) ([]byte, error) {
	args := []string{"-"}
	if region != "" {
		if !regionRE.MatchString(region) {
			return nil, errors.New("a region is X,Y WIDTHxHEIGHT")
		}
		args = []string{"-g", region, "-"}
	}
	return d.inside(nil, "grim", args...)
}

// --- keyboard ---

func (d *Desktop) Type(text string) error {
	_, err := d.inside(nil, "wtype", "--", text)
	return err
}

var keyNames = map[string]string{
	"enter": "Return", "return": "Return", "esc": "Escape", "escape": "Escape", "tab": "Tab",
	"backspace": "BackSpace", "delete": "Delete", "del": "Delete", "home": "Home", "end": "End",
	"up": "Up", "down": "Down", "left": "Left", "right": "Right", "pageup": "Page_Up", "pagedown": "Page_Down",
}

func keyArgs(combo string) ([]string, error) {
	parts := strings.Split(combo, "+")
	key := parts[len(parts)-1]
	if key == "" {
		return nil, fmt.Errorf("bad key %q (the plus sign is \"plus\")", combo)
	}
	if k, ok := keyNames[strings.ToLower(key)]; ok {
		key = k
	}
	args, release := []string{}, []string{}
	for _, m := range parts[:len(parts)-1] {
		m = strings.ToLower(m)
		switch m {
		case "super", "meta", "win":
			m = "logo"
		case "control":
			m = "ctrl"
		}
		if !slices.Contains([]string{"ctrl", "shift", "alt", "logo", "altgr"}, m) {
			return nil, fmt.Errorf("unknown modifier in %q", combo)
		}
		args, release = append(args, "-M", m), append(release, "-m", m)
	}
	return append(append(args, "-k", key), release...), nil
}

func (d *Desktop) Key(combos []string) error {
	for _, c := range combos {
		args, err := keyArgs(c)
		if err != nil {
			return err
		}
		if _, err := d.inside(nil, "wtype", args...); err != nil {
			return err
		}
	}
	return nil
}

// --- mouse ---

func (d *Desktop) pointer(use func(*Pointer) error) error {
	s, err := d.state()
	if err != nil {
		return err
	}
	out, err := d.inside(nil, "hyprctl", "monitors", "-j")
	if err != nil {
		return err
	}
	var ms []struct {
		Width, Height int
		Scale         float64
	}
	if err := json.Unmarshal(out, &ms); err != nil || len(ms) == 0 {
		return errors.New("the desktop has no monitor")
	}
	p, err := dialPointer(filepath.Join(runtimeDir(), s.Display),
		int(math.Round(float64(ms[0].Width)/ms[0].Scale)), int(math.Round(float64(ms[0].Height)/ms[0].Scale)))
	if err != nil {
		return err
	}
	defer p.Close()
	if err := use(p); err != nil {
		return err
	}
	return p.Sync()
}

func (d *Desktop) Move(x, y int) error {
	return d.pointer(func(p *Pointer) error { return p.Move(x, y) })
}

func (d *Desktop) Click(x, y int, button string) error {
	code, times := map[string]uint32{"left": 0x110, "double": 0x110, "right": 0x111, "middle": 0x112}[button], 1
	if code == 0 {
		return fmt.Errorf("unknown button %q", button)
	}
	if button == "double" {
		times = 2
	}
	return d.pointer(func(p *Pointer) error {
		if err := p.Move(x, y); err != nil {
			return err
		}
		for range times {
			if err := errors.Join(p.Button(code, true), p.Button(code, false)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *Desktop) Drag(x1, y1, x2, y2 int) error {
	return d.pointer(func(p *Pointer) error {
		const steps = 12
		if err := errors.Join(p.inBounds(x2, y2), p.Move(x1, y1)); err != nil {
			return err
		}
		err := p.Button(0x110, true)
		for i := 1; i <= steps; i++ {
			err = errors.Join(err, p.Move(x1+(x2-x1)*i/steps, y1+(y2-y1)*i/steps))
		}
		return errors.Join(err, p.Button(0x110, false))
	})
}

func (d *Desktop) Scroll(n int) error {
	return d.pointer(func(p *Pointer) error { return p.Scroll(n) })
}

// --- clipboard ---

// Copy fills the clipboard. Without a type, wl-copy works it out from the data.
func (d *Desktop) Copy(data []byte, mimeType string) error {
	env, err := d.env()
	if err != nil {
		return err
	}
	return copyTo(env, data, mimeType)
}

func copyTo(env []string, data []byte, mimeType string) error {
	var args []string
	if mimeType != "" {
		args = []string{"--type", mimeType}
	}
	if _, err := lookPath("wl-copy"); err != nil {
		return err
	}
	c := exec.Command("wl-copy", args...) // it stays in the background: no pipes to wait on
	c.Env, c.Stdin = env, bytes.NewReader(data)
	return c.Run()
}

func (d *Desktop) CopyFile(file string) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	return d.Copy(data, mime.TypeByExtension(filepath.Ext(file)))
}

// Paste returns the clipboard: an image if there is one, else its text.
func (d *Desktop) Paste() (string, []byte, error) {
	env, err := d.env()
	if err != nil {
		return "", nil, err
	}
	return pasteFrom(env)
}

func clipTypes(env []string) ([]string, error) {
	out, err := output(env, nil, "wl-paste", "--list-types")
	return strings.Fields(string(out)), err
}

func pasteFrom(env []string) (string, []byte, error) {
	types, err := clipTypes(env)
	if err != nil {
		return "", nil, err
	}
	i := slices.Index(types, "image/png")
	if i < 0 {
		i = slices.IndexFunc(types, func(t string) bool { return strings.HasPrefix(t, "image/") })
	}
	if i >= 0 {
		data, err := output(env, nil, "wl-paste", "--type", types[i])
		return types[i], data, err
	}
	data, err := output(env, nil, "wl-paste", "--no-newline")
	return "text/plain", data, err
}
