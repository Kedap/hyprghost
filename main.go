// hyprghost gives AI agents their own hidden Hyprland desktop: they see and use
// graphical programs without touching the user's focus, pointer or clipboard.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const usage = `hyprghost: a hidden Hyprland desktop for AI agents

  open [--config F.lua] [--size 1280x800] [--env K=V]...
  run CMD...                 start a program inside and return at once
  wait TEXT [SECONDS]        until a window's class or title contains TEXT
  shot [FILE] [X,Y WxH]      take a PNG screenshot; prints its path
  windows                    class, title, position and size of each window
  type TEXT
  key COMBO...               e.g. ctrl+l Return
  click X Y [left|right|middle|double]
  move X Y  |  drag X1 Y1 X2 Y2  |  scroll N     (N > 0 scrolls down)
  copy TEXT  |  copy --file IMAGE  |  copy < FILE
  paste [FILE]               prints text; saves an image and prints its path
  show [--clipboard] [NAME]  show or hide the desktop on your screen;
                             --clipboard shares yours while it is visible
  list                       names of the open desktops
  env                        shell variables to use other tools inside
  exec [--open] [--legacy-dispatch] CMD...    run in the foreground inside
  mcp                        serve all of this over MCP (stdio)
  close

Set HYPRGHOST=name to use several desktops at once.
`

func version() string {
	if i, ok := debug.ReadBuildInfo(); ok && i.Main.Version != "" {
		return i.Main.Version
	}
	return "dev"
}

func main() {
	if filepath.Base(os.Args[0]) == "hyprctl" {
		fail(legacyHyprctl(os.Args[1:]))
	}
	name := os.Getenv("HYPRGHOST")
	if name == "" {
		name = "agent"
	}
	fail(cli(newDesktop(name), os.Args[1:]))
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "hyprghost:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

var errUsage = errors.New("wrong arguments; see: hyprghost help")

func cli(d *Desktop, args []string) error {
	if len(args) == 0 {
		args = []string{"help"}
	}
	cmd, args := args[0], args[1:]
	n := len(args)
	switch {
	case cmd == "help" || cmd == "--help" || cmd == "-h":
		fmt.Print(usage)
		return nil
	case cmd == "version" || cmd == "--version":
		fmt.Println(version())
		return nil
	case cmd == "open":
		o, err := openOptions(args)
		if err != nil {
			return err
		}
		if err := d.Open(o); err != nil {
			return err
		}
		fmt.Printf("open (%s); to watch it: hyprghost show\n", o.Size)
		return nil
	case cmd == "close":
		return d.Close()
	case cmd == "list":
		for _, name := range openDesktops() {
			fmt.Println(name)
		}
		return nil
	case cmd == "show":
		show := (*Desktop).Show
		if n > 0 && args[0] == "--clipboard" {
			show, args = (*Desktop).ShowShared, args[1:]
		}
		if len(args) > 1 || len(args) == 1 && strings.HasPrefix(args[0], "-") {
			return errUsage
		}
		if len(args) == 1 {
			d = newDesktop(args[0])
		}
		return show(d)
	case cmd == "share-clipboard" && n == 0: // started by show --clipboard
		return d.shareClipboard()
	case cmd == "mcp":
		return serveMCP(d)
	case cmd == "run" && n > 0:
		return d.Run(args)
	case cmd == "wait" && (n == 1 || n == 2):
		secs := 10.0
		if n == 2 {
			var err error
			if secs, err = strconv.ParseFloat(args[1], 64); err != nil {
				return errUsage
			}
		}
		w, err := d.Wait(args[0], time.Duration(secs*float64(time.Second)))
		if err == nil {
			fmt.Println(w)
		}
		return err
	case cmd == "shot" && n <= 3:
		var region string
		if n >= 2 {
			region, args = args[n-2]+" "+args[n-1], args[:n-2]
		}
		file := filepath.Join(d.dir, "shot-"+time.Now().Format("150405.000")+".png")
		if len(args) == 1 {
			file = args[0]
		}
		png, err := d.Shot(region)
		if err != nil {
			return err
		}
		return save(file, png)
	case cmd == "windows" && n == 0:
		ws, err := d.Windows()
		for _, w := range ws {
			fmt.Println(w)
		}
		return err
	case cmd == "type" && n > 0:
		return d.Type(strings.Join(args, " "))
	case cmd == "key" && n > 0:
		return d.Key(args)
	case cmd == "click" && (n == 2 || n == 3):
		p, err := ints(args[:2])
		if err != nil {
			return err
		}
		button := "left"
		if n == 3 {
			button = args[2]
		}
		return d.Click(p[0], p[1], button)
	case cmd == "move" && n == 2:
		p, err := ints(args)
		if err != nil {
			return err
		}
		return d.Move(p[0], p[1])
	case cmd == "drag" && n == 4:
		p, err := ints(args)
		if err != nil {
			return err
		}
		return d.Drag(p[0], p[1], p[2], p[3])
	case cmd == "scroll" && n == 1:
		p, err := ints(args)
		if err != nil {
			return err
		}
		return d.Scroll(p[0])
	case cmd == "copy" && n == 2 && args[0] == "--file":
		return d.CopyFile(args[1])
	case cmd == "copy" && n == 0:
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		return d.Copy(data, "")
	case cmd == "copy":
		return d.Copy([]byte(strings.Join(args, " ")), "text/plain;charset=utf-8")
	case cmd == "paste" && n <= 1:
		mime, data, err := d.Paste()
		if err != nil {
			return err
		}
		if n == 1 {
			return save(args[0], data)
		}
		if ext, ok := strings.CutPrefix(mime, "image/"); ok {
			return save(filepath.Join(d.dir, "clipboard-"+time.Now().Format("150405")+"."+ext), data)
		}
		_, err = os.Stdout.Write(data)
		return err
	case cmd == "env" && n == 0:
		s, err := d.state()
		if err != nil {
			return err
		}
		fmt.Println("unset DISPLAY")
		for _, kv := range s.vars() {
			k, v, _ := strings.Cut(kv, "=")
			fmt.Printf("export %s=%s\n", k, shQuote(v))
		}
		return nil
	case cmd == "exec":
		return execInside(d, args)
	}
	return errUsage
}

func openOptions(args []string) (Options, error) {
	o := Options{Size: "1280x800"}
	for ; len(args) > 0; args = args[2:] {
		if len(args) < 2 {
			return o, errUsage
		}
		switch args[0] {
		case "--config":
			o.Config = args[1]
		case "--size":
			o.Size = args[1]
		case "--env":
			o.Env = append(o.Env, args[1])
		default:
			return o, errUsage
		}
	}
	return o, nil
}

func ints(args []string) ([]int, error) {
	out := make([]int, len(args))
	for i, a := range args {
		n, err := strconv.Atoi(a)
		if err != nil {
			return nil, fmt.Errorf("%q is not a number", a)
		}
		out[i] = n
	}
	return out, nil
}

func save(file string, data []byte) error {
	if err := os.WriteFile(file, data, 0o600); err != nil {
		return err
	}
	fmt.Println(file)
	return nil
}

// execInside replaces this process with CMD, so that stdio servers such as other
// MCP servers can live inside the hidden desktop.
func execInside(d *Desktop, args []string) error {
	open, legacy := false, false
	for len(args) > 0 && strings.HasPrefix(args[0], "--") {
		switch args[0] {
		case "--open":
			open = true
		case "--legacy-dispatch":
			legacy = true
		default:
			return errUsage
		}
		args = args[1:]
	}
	if len(args) == 0 {
		return errUsage
	}
	if _, err := d.state(); err != nil && open {
		if err := d.Open(Options{Size: "1280x800"}); err != nil {
			return err
		}
	}
	env, err := d.env()
	if err != nil {
		return err
	}
	path, err := lookPath(args[0])
	if err != nil {
		return err
	}
	if legacy {
		if env, err = legacyEnv(d, env); err != nil {
			return err
		}
	}
	return syscall.Exec(path, args, env)
}
