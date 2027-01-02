package main

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRequestEncoding(t *testing.T) {
	if binary.NativeEndian.Uint16([]byte{1, 0}) != 1 {
		t.Skip("expected bytes are little endian")
	}
	for _, tc := range []struct {
		name string
		got  []byte
		want string
	}{
		{"new id", request(1, 1, uint32(2)), "\x01\x00\x00\x00\x01\x00\x0c\x00\x02\x00\x00\x00"},
		{"string with padding", request(2, 0, uint32(5), "wl_seat", uint32(1), uint32(4)),
			"\x02\x00\x00\x00\x00\x00\x20\x00\x05\x00\x00\x00\x08\x00\x00\x00wl_seat\x00\x01\x00\x00\x00\x04\x00\x00\x00"},
		{"padded", request(2, 3, "ab"), "\x02\x00\x00\x00\x03\x00\x10\x00\x03\x00\x00\x00ab\x00\x00"},
	} {
		if string(tc.got) != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

func TestReadEvent(t *testing.T) {
	object, opcode, body, err := readEvent(bytes.NewReader(request(2, 7, uint32(9), "wl_seat", uint32(8))))
	if err != nil || object != 2 || opcode != 7 {
		t.Fatalf("object %d opcode %d err %v", object, opcode, err)
	}
	if uint32At(body, 0) != 9 || stringAt(body, 4) != "wl_seat" {
		t.Errorf("body %q", body)
	}
	if stringAt(body[:8], 4) != "" || uint32At(body, len(body)) != 0 {
		t.Error("a short body must give zero values")
	}
	if _, _, _, err := readEvent(bytes.NewReader([]byte{1, 0, 0, 0, 0, 0, 0, 0})); err == nil {
		t.Error("size 0 accepted")
	}
}

type received struct {
	object uint32
	opcode uint16
}

// fakeCompositor offers the globals and answers until the client disconnects.
// It returns the requests it got and the keymap.
func fakeCompositor(t *testing.T, caps uint32, globals ...string) (*net.UnixConn, func() ([]received, string)) {
	t.Helper()
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(t.TempDir(), "s"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	conn, err := net.DialUnix("unix", nil, l.Addr().(*net.UnixAddr))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := l.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	srv.SetDeadline(time.Now().Add(5 * time.Second))
	var got []received
	var keymap string
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer srv.Close()
		r := &fdReader{conn: srv}
		for {
			object, opcode, body, err := readEvent(r)
			if err != nil {
				return
			}
			got = append(got, received{object, opcode})
			switch {
			case object == displayID && opcode == displayGetRegistry:
				for i, g := range globals {
					srv.Write(request(registryID, registryGlobal, uint32(i+10), g, uint32(1)))
				}
			case object == displayID && opcode == displaySync:
				if len(got) > 2 {
					srv.Write(request(seatID, seatCapabilities, caps))
				}
				srv.Write(request(uint32At(body, 0), callbackDone, uint32(0)))
			case object == keyboardID && opcode == keyboardKeymap:
				b := make([]byte, uint32At(body, 4))
				if f := os.NewFile(uintptr(r.fd), "keymap"); f != nil {
					f.ReadAt(b, 0)
					f.Close()
				}
				keymap = string(b)
			}
		}
	}()
	return conn, func() ([]received, string) {
		conn.Close()
		<-done
		return got, keymap
	}
}

// fdReader remembers the descriptor received along the way.
type fdReader struct {
	conn *net.UnixConn
	fd   int
}

func (r *fdReader) Read(p []byte) (int, error) {
	oob := make([]byte, syscall.CmsgSpace(4))
	n, oobn, _, _, err := r.conn.ReadMsgUnix(p, oob)
	if oobn > 0 {
		if msgs, err := syscall.ParseSocketControlMessage(oob[:oobn]); err == nil {
			if fds, err := syscall.ParseUnixRights(&msgs[0]); err == nil {
				r.fd = fds[0]
			}
		}
	}
	if n == 0 && err == nil && len(p) > 0 {
		err = io.EOF
	}
	return n, err
}

var allGlobals = []string{"wl_compositor", "wl_seat", "zwp_virtual_keyboard_manager_v1", "zwlr_virtual_pointer_manager_v1"}

// The exact list of requests: nothing is ever sent to the pointer, and the
// keyboard gets its layout and nothing else.
func TestCreateDevices(t *testing.T) {
	conn, result := fakeCompositor(t, seatPointer|seatKeyboard, allGlobals...)
	err := createDevices(conn)
	got, keymap := result()
	if err != nil {
		t.Fatal(err)
	}
	want := []received{
		{displayID, displayGetRegistry}, {displayID, displaySync},
		{registryID, registryBind}, {registryID, registryBind}, {registryID, registryBind},
		{pointerManagerID, managerCreate}, {keyboardManagerID, managerCreate},
		{keyboardID, keyboardKeymap}, {displayID, displaySync},
	}
	if len(got) != len(want) {
		t.Fatalf("requests %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("request %d: %v, want %v", i, got[i], want[i])
		}
	}
	if keymap != usKeymap+"\x00" {
		t.Errorf("keymap %q", keymap)
	}
}

func TestCreateDevicesFails(t *testing.T) {
	for _, tc := range []struct {
		name    string
		caps    uint32
		globals []string
		want    string
	}{
		{"no pointer protocol", 3, allGlobals[:3], "does not offer zwlr_virtual_pointer_manager_v1"},
		{"no keyboard capability", seatPointer, allGlobals, "capabilities 0x1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, result := fakeCompositor(t, tc.caps, tc.globals...)
			err := createDevices(conn)
			result()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want %q", err, tc.want)
			}
		})
	}
}
