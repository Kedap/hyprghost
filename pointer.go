package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// Pointer is a minimal Wayland client: just enough of the protocol for
// zwlr_virtual_pointer_v1, so clicks need no uinput, root or C libraries.
type Pointer struct {
	c             net.Conn
	width, height int
}

const (
	display  = 1
	registry = 2
	callback = 3
	manager  = 4
	pointer  = 5
)

const managerName = "zwlr_virtual_pointer_manager_v1"

var native = binary.NativeEndian

func dialPointer(socket string, width, height int) (*Pointer, error) {
	c, err := net.DialTimeout("unix", socket, 5*time.Second)
	if err != nil {
		return nil, err
	}
	c.SetDeadline(time.Now().Add(30 * time.Second))
	p := &Pointer{c, width, height}
	var name uint32
	err = errors.Join(p.send(display, 1, uint32(registry)), // get_registry
		p.sync(callback, func(n uint32, iface string) {
			if iface == managerName {
				name = n
			}
		}))
	if err == nil && name == 0 {
		err = errors.New("this Hyprland has no virtual pointer")
	}
	if err == nil {
		err = errors.Join(p.send(registry, 0, name, managerName, uint32(1), uint32(manager)), // bind
			p.send(manager, 0, uint32(0), uint32(pointer))) // create_virtual_pointer
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return p, nil
}

func (p *Pointer) Close() error { return p.c.Close() }

func (p *Pointer) send(object uint32, opcode uint16, args ...any) error {
	msg := make([]byte, 8)
	for _, a := range args {
		switch a := a.(type) {
		case uint32:
			msg = native.AppendUint32(msg, a)
		case int32:
			msg = native.AppendUint32(msg, uint32(a))
		case string:
			msg = native.AppendUint32(msg, uint32(len(a)+1))
			msg = append(msg, a...)
			msg = append(msg, make([]byte, 4-len(a)%4)...) // NUL and padding
		}
	}
	native.PutUint32(msg, object)
	native.PutUint32(msg[4:], uint32(len(msg))<<16|uint32(opcode))
	_, err := p.c.Write(msg)
	return err
}

// sync waits until the compositor has handled everything sent so far.
func (p *Pointer) sync(id uint32, global func(uint32, string)) error {
	if err := p.send(display, 0, id); err != nil {
		return err
	}
	head := make([]byte, 8)
	for {
		if _, err := io.ReadFull(p.c, head); err != nil {
			return err
		}
		object, word := native.Uint32(head), native.Uint32(head[4:])
		if word>>16 < 8 {
			return errors.New("bad Wayland message")
		}
		body := make([]byte, word>>16-8)
		if _, err := io.ReadFull(p.c, body); err != nil {
			return err
		}
		switch opcode := word & 0xffff; {
		case object == id:
			return nil
		case object == display && opcode == 0:
			return fmt.Errorf("Wayland error: %s", strings.Trim(string(body[min(12, len(body)):]), "\x00"))
		case object == registry && opcode == 0 && global != nil && len(body) >= 8:
			if n := int(native.Uint32(body[4:])); n > 0 && 8+n <= len(body) {
				global(native.Uint32(body), string(body[8:8+n-1]))
			}
		}
	}
}

func (p *Pointer) Sync() error { return p.sync(6, nil) }

// eventTime is in the clock of Hyprland's own events. With any other, GTK takes a
// click for a long press and closes the menu that it just opened.
func eventTime() uint32 {
	var ts syscall.Timespec
	const monotonic = 1
	syscall.Syscall(syscall.SYS_CLOCK_GETTIME, monotonic, uintptr(unsafe.Pointer(&ts)), 0)
	return uint32(ts.Nano() / 1e6)
}

func (p *Pointer) event(opcode uint16, args ...any) error {
	now := eventTime()
	err := errors.Join(p.send(pointer, opcode, append([]any{now}, args...)...), p.send(pointer, 4)) // frame
	time.Sleep(30 * time.Millisecond)                                                               // programs miss instant clicks
	return err
}

func (p *Pointer) inBounds(x, y int) error {
	if x < 0 || y < 0 || x >= p.width || y >= p.height {
		return fmt.Errorf("%d,%d is outside the %dx%d desktop", x, y, p.width, p.height)
	}
	return nil
}

func (p *Pointer) Move(x, y int) error {
	if err := p.inBounds(x, y); err != nil {
		return err
	}
	return p.event(1, uint32(x), uint32(y), uint32(p.width), uint32(p.height))
}

func (p *Pointer) Button(code uint32, down bool) error {
	var state uint32
	if down {
		state = 1
	}
	return p.event(2, code, state)
}

func (p *Pointer) Scroll(n int) error {
	step := int32(1)
	if n < 0 {
		step, n = -1, -n
	}
	for range min(n, 200) {
		// axis_source wheel, then axis_discrete: 15 units (24.8 fixed point) per notch
		if err := errors.Join(p.send(pointer, 5, uint32(0)), p.event(7, uint32(0), step*15*256, step)); err != nil {
			return err
		}
	}
	return nil
}
