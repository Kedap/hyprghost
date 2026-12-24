package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestKeyArgs(t *testing.T) {
	got, _ := keyArgs("super+Shift+enter")
	if want := "-M logo -M shift -k Return -m logo -m shift"; strings.Join(got, " ") != want {
		t.Errorf("got %q, want %q", got, want)
	}
	for _, bad := range []string{"ctrl+", "hyper+a", ""} {
		if _, err := keyArgs(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}

func TestTranslateDispatch(t *testing.T) {
	for in, want := range map[string]string{
		"--instance S dispatch movecursor 10 -20":   "--instance S dispatch hl.dsp.cursor.move({ x = 10, y = -20 })",
		"dispatch focuswindow address:0xab":         `dispatch hl.dsp.focus({ window = "address:0xab" })`,
		"dispatch workspace 2":                      `dispatch hl.dsp.focus({ workspace = "2" })`,
		"dispatch workspace \"}) os.execute(\"x\")": `dispatch hl.dsp.focus({ workspace = "\034\125\041 os.execute\040\034x\034\041" })`,
		"dispatch hl.dsp.exit()":                    "dispatch hl.dsp.exit()",
		"-j clients":                                "-j clients",
	} {
		if got := strings.Join(translateDispatch(strings.Split(in, " ")), " "); got != want {
			t.Errorf("%s:\n got %s\nwant %s", in, got, want)
		}
	}
}

// ghost builds the program and opens a desktop with it. These tests need Hyprland;
// they only check that the user's session was left alone, never change it.
func ghost(t *testing.T) func(...string) (string, error) {
	t.Helper()
	if os.Getenv("HYPRLAND_INSTANCE_SIGNATURE") == "" {
		t.Skip("not in a Hyprland session")
	}
	bin := filepath.Join(t.TempDir(), "hyprghost")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	t.Setenv("HYPRGHOST", fmt.Sprintf("test-%d", os.Getpid()))
	t.Setenv("HYPRGHOST_TEST_BIN", bin)
	return func(args ...string) (string, error) {
		c := exec.Command(bin, args...)
		c.WaitDelay = time.Second
		var out, errs bytes.Buffer
		c.Stdout, c.Stderr = &out, &errs
		err := c.Run()
		return strings.TrimSpace(out.String() + errs.String()), err
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 60 {
		if ok() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Errorf("%s: did not happen", what)
}

// leaked tells whether data is in the user's clipboard. They may copy things of
// their own during the test, so "unchanged" would be the wrong question.
func leaked(data []byte) bool {
	out, _ := exec.Command("wl-paste", "--no-newline").Output()
	return bytes.Equal(out, data)
}

func stolen() bool {
	out, _ := exec.Command("hyprctl", "activewindow", "-j").Output()
	return bytes.Contains(out, []byte(`"class": "aquamarine"`))
}

func testImage(t *testing.T) string {
	img := image.NewRGBA(image.Rect(0, 0, 60, 40))
	for i := range 60 * 40 {
		img.Set(i%60, i/60, color.RGBA{200, 40, uint8(i), 255})
	}
	file := filepath.Join(t.TempDir(), "a.png")
	f, _ := os.Create(file)
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestDesktop(t *testing.T) {
	hg := ghost(t)
	if out, err := hg("click", "1", "1"); err == nil || !strings.Contains(out, "hyprghost open") {
		t.Errorf("without a desktop: %q %v", out, err)
	}
	if out, err := hg("open"); err != nil {
		t.Fatal(out)
	}
	t.Cleanup(func() { hg("close") })
	do := func(args ...string) string {
		t.Helper()
		out, err := hg(args...)
		if err != nil {
			t.Errorf("%v: %s", args, out)
		}
		return out
	}
	size := func(file string) string {
		f, err := os.Open(file)
		if err != nil {
			return err.Error()
		}
		defer f.Close()
		c, _, err := image.DecodeConfig(f)
		return fmt.Sprint(c.Width, "x", c.Height, " ", err)
	}

	tmp := t.TempDir()
	if got := size(do("shot", filepath.Join(tmp, "a.png"))); got != "1280x800 <nil>" {
		t.Error("shot:", got)
	}
	if got := size(do("shot", filepath.Join(tmp, "b.png"), "10,20", "300x200")); got != "300x200 <nil>" {
		t.Error("region:", got)
	}
	if out, err := hg("open"); err == nil {
		t.Error("opened twice:", out)
	}
	if out, err := hg("run", "no-such-program"); err == nil || !strings.Contains(out, "no-such-program not found") {
		t.Error("missing program:", out)
	}
	if out, err := hg("click", "5000", "10"); err == nil {
		t.Error("clicked outside:", out)
	}

	t.Run("mouse and keyboard", func(t *testing.T) {
		if _, err := exec.LookPath("rofi"); err != nil {
			t.Skip("needs rofi")
		}
		theme, rows, picked := filepath.Join(tmp, "t.rasi"), filepath.Join(tmp, "rows"), filepath.Join(tmp, "picked")
		os.WriteFile(rows, []byte("one\ntwo\nthree\n"), 0o600)
		os.WriteFile(theme, []byte(`configuration {
 me-select-entry: "";
 me-accept-entry: "MousePrimary";
}
* { font: "Sans 12"; }
window { location: north west; anchor: north west; width: 400px; padding: 0; border: 0; }
mainbox { children: [ listview ]; }
listview { lines: 3; spacing: 0; padding: 0; border: 0; fixed-height: true; }
element { padding: 15px; }
`), 0o600)
		rofi := func(act func(), args ...string) string {
			os.Remove(picked)
			do("run", "sh", "-c", fmt.Sprintf("rofi -dmenu %s <%s >%s", strings.Join(args, " "), rows, picked))
			eventually(t, "rofi", func() bool { return strings.Contains(do("exec", "hyprctl", "layers"), "rofi") })
			time.Sleep(400 * time.Millisecond)
			act()
			eventually(t, "choice", func() bool { b, _ := os.ReadFile(picked); return len(b) > 0 })
			b, _ := os.ReadFile(picked)
			time.Sleep(200 * time.Millisecond)
			return strings.TrimSpace(string(b))
		}
		if got := rofi(func() { do("click", "100", "75") }, "-theme", theme); got != "two" {
			t.Errorf("click chose %q", got)
		}
		if got := rofi(func() { do("type", "ñandú & té"); do("key", "ctrl+Return") }); got != "ñandú & té" {
			t.Errorf("typed %q", got)
		}
	})

	t.Run("clipboard", func(t *testing.T) {
		do("copy", "ghost text")
		if got := do("paste"); got != "ghost text" {
			t.Errorf("text: %q", got)
		}
		if leaked([]byte("ghost text")) {
			t.Error("text reached the user's clipboard")
		}
		img := testImage(t)
		do("copy", "--file", img)
		want, _ := os.ReadFile(img)
		got, _ := os.ReadFile(do("paste", filepath.Join(tmp, "pasted.png")))
		if !bytes.Equal(got, want) {
			t.Error("the pasted image differs")
		}
		if leaked(want) {
			t.Error("the image reached the user's clipboard")
		}
	})

	if got := do("exec", "--legacy-dispatch", "sh", "-c", "hyprctl dispatch movecursor 33 44"); got != "ok" {
		t.Error("legacy dispatch:", got)
	}
	if got := do("exec", "hyprctl", "cursorpos"); got != "33, 44" {
		t.Error("cursor at", got)
	}
	if stolen() {
		t.Error("the hidden desktop took the user's focus")
	}

	do("run", "sleep", "4321")
	eventually(t, "sleep", func() bool { return exec.Command("pgrep", "-fx", "sleep 4321").Run() == nil })
	do("close")
	eventually(t, "end of programs", func() bool { return exec.Command("pgrep", "-fx", "sleep 4321").Run() != nil })
	if out, _ := hg("list"); strings.Contains(out, os.Getenv("HYPRGHOST")) {
		t.Error("still listed after close")
	}
	if _, err := os.Stat(newDesktop(os.Getenv("HYPRGHOST")).dir); err == nil {
		t.Error("close left files behind")
	}
}

func TestMCP(t *testing.T) {
	ghost(t)
	ctx := context.Background()
	cmd := exec.Command(os.Getenv("HYPRGHOST_TEST_BIN"), "mcp")
	cmd.Env = slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, "HYPRGHOST=") })
	s, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	call := func(name string, args map[string]any) mcp.Content {
		t.Helper()
		r, err := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(name, err)
		}
		if r.IsError {
			t.Fatal(name, r.Content[0].(*mcp.TextContent).Text)
		}
		return r.Content[0]
	}
	img := testImage(t)
	call("run", map[string]any{"command": []string{"sleep", "60"}})
	call("copy", map[string]any{"file": img})
	want, _ := os.ReadFile(img)
	if got, ok := call("paste", nil).(*mcp.ImageContent); !ok || !bytes.Equal(got.Data, want) {
		t.Error("paste did not return the image")
	}
	if got, ok := call("screenshot", nil).(*mcp.ImageContent); !ok || !bytes.HasPrefix(got.Data, []byte("\x89PNG")) {
		t.Error("screenshot is not a PNG")
	}
	call("click", map[string]any{"x": 10, "y": 10})
	if r, err := s.CallTool(ctx, &mcp.CallToolParams{Name: "key", Arguments: map[string]any{"keys": []string{"hyper+x"}}}); err != nil || !r.IsError {
		t.Error("a bad key should be a tool error")
	}
	d := newDesktop(fmt.Sprintf("mcp-%d", cmd.Process.Pid))
	if _, err := d.state(); err != nil {
		t.Error("the desktop is not open:", err)
	}
	s.Close()
	eventually(t, "close on disconnect", func() bool { _, err := os.Stat(d.dir); return err != nil })
}

// The "user" here is another hidden desktop, so the real clipboard stays untouched.
func TestSharedClipboard(t *testing.T) {
	hg := ghost(t)
	if out, err := hg("open"); err != nil {
		t.Fatal(out)
	}
	t.Cleanup(func() { hg("close") })
	bin, name := os.Getenv("HYPRGHOST_TEST_BIN"), os.Getenv("HYPRGHOST")+"-inner"
	user := func(args ...string) string {
		out, _ := hg(append([]string{"exec"}, args...)...)
		return out
	}
	inner := func(args ...string) string {
		return user(append([]string{"env", "HYPRGHOST=" + name, bin}, args...)...)
	}
	if out := inner("open"); !strings.HasPrefix(out, "open") {
		t.Fatal(out)
	}
	t.Cleanup(func() { inner("close") })
	userCopy := func(args ...string) {
		user("sh", "-c", `wl-copy "$@" >/dev/null 2>&1`, "sh", args[0], args[1], args[2])
	}
	userPaste := func() string { return user("wl-paste", "--no-newline") }
	text := "text/plain;charset=utf-8"

	// Old contents of the hidden desktop must not reach the user, nor a password go in.
	inner("copy", "old")
	userCopy("--sensitive", "--", "secret") // wl-clipboard 2.3
	if out := inner("show", "--clipboard"); out != "" {
		t.Fatal(out)
	}
	time.Sleep(time.Second)
	if got := inner("paste"); got != "old" {
		t.Errorf("inside, after a password: %q", got)
	}
	if got := userPaste(); got != "secret" {
		t.Errorf("the user's clipboard became %q", got)
	}

	userCopy("--type", text, "from the user")
	eventually(t, "user to hidden", func() bool { return inner("paste") == "from the user" })
	inner("copy", "from inside")
	eventually(t, "hidden to user", func() bool { return userPaste() == "from inside" })
	img := testImage(t)
	want, _ := os.ReadFile(img)
	inner("copy", "--file", img)
	eventually(t, "image to user", func() bool { return userPaste() == strings.TrimSpace(string(want)) })

	inner("show")
	time.Sleep(time.Second)
	userCopy("--type", text, "private")
	time.Sleep(time.Second)
	if got := inner("paste"); got == "private" {
		t.Error("still shared after hiding")
	}
}

// The accessibility bus of a session is a socket named after DISPLAY. Sharing the
// name would leave screen readers and similar tools without the user's.
func TestAccessibilityBus(t *testing.T) {
	hg := ghost(t)
	if out, err := hg("open"); err != nil {
		t.Fatal(out)
	}
	t.Cleanup(func() { hg("close") })
	out, err := hg("exec", "busctl", "--user", "call", "org.a11y.Bus", "/org/a11y/bus", "org.a11y.Bus", "GetAddress")
	if err != nil {
		t.Skip("needs at-spi2-core: ", out)
	}
	socket := filepath.Join(runtimeDir(), "at-spi", "bus_hyprghost-"+os.Getenv("HYPRGHOST"))
	if !strings.Contains(out, socket) {
		t.Errorf("the bus is %s, want %s", out, socket)
	}
	hg("close")
	if _, err := os.Stat(socket); err == nil {
		t.Error("the socket was left behind")
	}
}
