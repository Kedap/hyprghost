package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"time"
)

// Visible tells whether the desktop is on the user's screen.
func (d *Desktop) Visible() bool {
	var monitors []struct {
		Special struct {
			Name string `json:"name"`
		} `json:"specialWorkspace"`
	}
	out, err := output(nil, nil, "hyprctl", "monitors", "-j")
	if err != nil || json.Unmarshal(out, &monitors) != nil {
		return false
	}
	for _, m := range monitors {
		if m.Special.Name == "special:"+d.special() {
			return true
		}
	}
	return false
}

// ShowShared is Show, and shares the clipboard until the desktop is hidden again.
func (d *Desktop) ShowShared() error {
	for _, tool := range []string{"wl-copy", "wl-paste"} {
		if _, err := lookPath(tool); err != nil {
			return err
		}
	}
	if err := d.Show(); err != nil || !d.Visible() {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	c := exec.Command(self, "share-clipboard")
	c.Env = setEnv(os.Environ(), "HYPRGHOST="+d.name)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return c.Start()
}

// shareClipboard carries what is copied on one side to the other while the desktop
// is visible. Passwords that a manager marks as such stay where they are.
func (d *Desktop) shareClipboard() error {
	ghost, err := d.env()
	if err != nil {
		return err
	}
	user := os.Environ()
	// What was already inside is not news; it would replace what the user has.
	_, last, _ := pasteFrom(ghost)
	carry := func(from, to []string) {
		types, err := clipTypes(from)
		if err != nil || slices.Contains(types, "x-kde-passwordManagerHint") {
			return
		}
		mime, data, err := pasteFrom(from)
		if err != nil || len(data) == 0 || bytes.Equal(data, last) {
			return // nothing new, or our own copy coming back
		}
		if mime == "text/plain" {
			mime = "text/plain;charset=utf-8"
		}
		if copyTo(to, data, mime) == nil {
			last = data
		}
	}
	carry(user, ghost)

	fromUser, stopUser, err := watchClipboard(user)
	if err != nil {
		return err
	}
	defer stopUser()
	fromGhost, stopGhost, err := watchClipboard(ghost)
	if err != nil {
		return err
	}
	defer stopGhost()
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		// Hidden first: a copy made after hiding must not cross.
		if _, err := d.state(); err != nil || !d.Visible() {
			return nil
		}
		select {
		case <-fromUser:
			if d.Visible() {
				carry(user, ghost)
			}
		case <-fromGhost:
			if d.Visible() {
				carry(ghost, user)
			}
		case <-tick.C:
		}
	}
}

// watchClipboard signals each change of the clipboard of a session.
func watchClipboard(env []string) (<-chan struct{}, func(), error) {
	c := exec.Command("wl-paste", "--watch", "echo")
	c.Env = env
	out, err := c.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := c.Start(); err != nil {
		return nil, nil, err
	}
	changes := make(chan struct{}, 1)
	go func() {
		for s := bufio.NewScanner(out); s.Scan(); {
			select {
			case changes <- struct{}{}:
			default: // one is already waiting
			}
		}
	}()
	return changes, func() { c.Process.Kill(); c.Wait() }, nil
}
