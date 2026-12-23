package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// Hyprland with a Lua config rejects "hyprctl dispatch movecursor 1 2". For tools
// that still speak it, "exec --legacy-dispatch" puts this program first in PATH
// under the name hyprctl: it translates those calls and runs the real one.

const realHyprctl = "HYPRGHOST_HYPRCTL"

func legacyEnv(d *Desktop, env []string) ([]string, error) {
	real, err := lookPath("hyprctl")
	if err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	bin := filepath.Join(d.dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		return nil, err
	}
	link := filepath.Join(bin, "hyprctl")
	os.Remove(link)
	if err := os.Symlink(self, link); err != nil {
		return nil, err
	}
	return setEnv(env, "PATH="+bin+":"+os.Getenv("PATH"), realHyprctl+"="+real), nil
}

func legacyHyprctl(args []string) error {
	real := os.Getenv(realHyprctl)
	return syscall.Exec(real, append([]string{real}, translateDispatch(args)...), os.Environ())
}

func translateDispatch(args []string) []string {
	i := slices.Index(args, "dispatch")
	if i < 0 || i+1 >= len(args) {
		return args
	}
	name, rest := args[i+1], strings.Fields(strings.Join(args[i+2:], " "))
	arg := strings.Join(rest, " ")
	var lua string
	switch {
	case name == "movecursor" && len(rest) == 2:
		p, err := ints(rest)
		if err != nil {
			return args
		}
		lua = luaCall("cursor.move", "x", p[0], "y", p[1])
	case name == "focuswindow" && arg != "":
		lua = luaCall("focus", "window", arg)
	case name == "workspace" && arg != "":
		lua = luaCall("focus", "workspace", arg)
	case name == "movetoworkspace" && arg != "":
		lua = luaCall("window.move", "workspace", arg)
	case name == "killactive":
		lua = luaCall("window.close")
	case name == "exit":
		lua = "hl.dsp.exit()"
	default:
		return args
	}
	return append(slices.Clone(args[:i+1]), lua)
}
