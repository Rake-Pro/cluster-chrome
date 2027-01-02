// seat-devices completes the headless Wayland session: an ordinary desktop has
// a pointer and a keyboard plugged in, a compositor without input devices has
// neither and pages then see a touch or TV layout. It creates one idle virtual
// pointer and one idle virtual keyboard, like the core devices every X server
// (Xvfb) has, and keeps them until the compositor goes away.
//
// The devices never move, click or type, by design: this is about the session
// being a complete desktop, not about simulating a user. There is no code here
// that encodes an input event, and the program takes no arguments and reads no
// commands. Do not add either.
package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// A link to cat. Once the devices exist all that is left is to hold the
// connection and wait for its end, which cat does without ever waking up; the
// Go runtime has a housekeeping thread that wakes up every minute. The link's
// name keeps the process name for healthcheck.
const holder = "/usr/local/lib/cluster-chrome/seat-devices"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "seat-devices:", err)
		os.Exit(1)
	}
}

func run() error {
	display := os.Getenv("WAYLAND_DISPLAY")
	if display == "" {
		return errors.New("WAYLAND_DISPLAY is not set")
	}
	if !filepath.IsAbs(display) {
		display = filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), display)
	}
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: display, Net: "unix"})
	if err != nil {
		return err
	}
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := createDevices(conn); err != nil {
		return err
	}
	fmt.Println("ready: the seat has a pointer and a keyboard")
	return hold(conn)
}

// hold becomes a process that reads the connection, and discards what it
// reads, until the compositor closes it.
func hold(conn *net.UnixConn) error {
	sock, err := conn.File()
	if err != nil {
		return err
	}
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	fd := int(sock.Fd())
	if err := syscall.SetNonblock(fd, false); err != nil {
		return err
	}
	// Dup3 without O_CLOEXEC: stdin and stdout survive the exec, the rest closes.
	if err := syscall.Dup3(fd, 0, 0); err != nil {
		return err
	}
	if err := syscall.Dup3(int(null.Fd()), 1, 0); err != nil {
		return err
	}
	return fmt.Errorf("exec %s: %w", holder, syscall.Exec(holder, []string{"seat-devices"}, os.Environ()))
}

// createDevices returns once the compositor has confirmed that its seat has
// pointer and keyboard capability.
func createDevices(conn *net.UnixConn) error {
	c := &client{conn: conn, globals: map[string]uint32{}}
	if err := c.send(displayID, displayGetRegistry, registryID); err != nil {
		return err
	}
	if err := c.roundtrip(); err != nil {
		return err
	}
	for _, b := range []struct {
		name string
		id   uint32
	}{{"wl_seat", seatID}, {"zwlr_virtual_pointer_manager_v1", pointerManagerID}, {"zwp_virtual_keyboard_manager_v1", keyboardManagerID}} {
		name, ok := c.globals[b.name]
		if !ok {
			return fmt.Errorf("the compositor does not offer %s", b.name)
		}
		// Version 1 of each has everything used here.
		if err := c.send(registryID, registryBind, name, b.name, uint32(1), b.id); err != nil {
			return err
		}
	}
	if err := c.send(pointerManagerID, managerCreate, seatID, pointerID); err != nil {
		return err
	}
	if err := c.send(keyboardManagerID, managerCreate, seatID, keyboardID); err != nil {
		return err
	}
	if err := c.sendKeymap(); err != nil {
		return err
	}
	if err := c.roundtrip(); err != nil {
		return err
	}
	if want := uint32(seatPointer | seatKeyboard); c.capabilities&want != want {
		return fmt.Errorf("the seat has capabilities %#x, want pointer and keyboard (%#x)", c.capabilities, want)
	}
	return nil
}

// The compositor resolves the names against its own xkb data.
const usKeymap = `xkb_keymap {
	xkb_keycodes { include "evdev+aliases(qwerty)" };
	xkb_types { include "complete" };
	xkb_compat { include "complete" };
	xkb_symbols { include "pc+us+inet(evdev)" };
};
`

// sendKeymap passes the layout as a file descriptor, NUL-terminated.
func (c *client) sendKeymap() error {
	f, err := os.CreateTemp("", "keymap")
	if err != nil {
		return err
	}
	defer f.Close()
	if err := os.Remove(f.Name()); err != nil {
		return err
	}
	if _, err := io.WriteString(f, usKeymap+"\x00"); err != nil {
		return err
	}
	msg := request(keyboardID, keyboardKeymap, uint32(keymapFormatXKBv1), uint32(len(usKeymap)+1))
	_, _, err = c.conn.WriteMsgUnix(msg, syscall.UnixRights(int(f.Fd())), nil)
	return err
}
