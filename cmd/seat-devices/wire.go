package main

// The part of the Wayland wire protocol needed here. A message is the object
// id, then size<<16|opcode, then the arguments, all in host byte order and
// padded to 32 bits. File descriptors travel as ancillary data only.

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
)

// Object ids. The client assigns them, without gaps.
const (
	displayID uint32 = iota + 1
	registryID
	firstSyncID
	seatID
	pointerManagerID
	keyboardManagerID
	pointerID
	keyboardID
	secondSyncID
)

// Requests. The input events of the two device interfaces are left out on
// purpose, see main.go.
const (
	displaySync        = 0
	displayGetRegistry = 1
	registryBind       = 0
	managerCreate      = 0 // create_virtual_pointer and create_virtual_keyboard
	keyboardKeymap     = 0

	keymapFormatXKBv1 = 1
)

// Events.
const (
	displayError     = 0
	registryGlobal   = 0
	callbackDone     = 0
	seatCapabilities = 0

	seatPointer  = 1
	seatKeyboard = 2
)

type client struct {
	conn         *net.UnixConn
	synced       bool              // the first sync id is used up
	globals      map[string]uint32 // interface to registry name
	capabilities uint32
}

// request encodes a message; args are uint32 or string.
func request(object uint32, opcode uint16, args ...any) []byte {
	b := binary.NativeEndian.AppendUint32(nil, object)
	b = append(b, 0, 0, 0, 0)
	for _, a := range args {
		switch a := a.(type) {
		case uint32:
			b = binary.NativeEndian.AppendUint32(b, a)
		case string: // length with the NUL, bytes, NUL, padding
			b = binary.NativeEndian.AppendUint32(b, uint32(len(a)+1))
			b = append(append(b, a...), 0)
			for len(b)%4 != 0 {
				b = append(b, 0)
			}
		default:
			panic(fmt.Sprintf("unsupported argument type %T", a))
		}
	}
	binary.NativeEndian.PutUint32(b[4:], uint32(len(b))<<16|uint32(opcode))
	return b
}

func (c *client) send(object uint32, opcode uint16, args ...any) error {
	_, err := c.conn.Write(request(object, opcode, args...))
	return err
}

func readEvent(r io.Reader) (object uint32, opcode uint16, body []byte, err error) {
	var h [8]byte
	if _, err = io.ReadFull(r, h[:]); err != nil {
		return
	}
	object = binary.NativeEndian.Uint32(h[:])
	word := binary.NativeEndian.Uint32(h[4:])
	opcode = uint16(word)
	size := word >> 16
	if size < 8 || size%4 != 0 {
		return 0, 0, nil, fmt.Errorf("invalid message size %d", size)
	}
	body = make([]byte, size-8)
	_, err = io.ReadFull(r, body)
	return
}

// uint32At and stringAt read an argument at an offset; a short body gives zero
// values.
func uint32At(b []byte, off int) uint32 {
	if len(b) < off+4 {
		return 0
	}
	return binary.NativeEndian.Uint32(b[off:])
}

func stringAt(b []byte, off int) string {
	n := int(uint32At(b, off))
	if n < 1 || n > len(b)-off-4 {
		return ""
	}
	return string(b[off+4 : off+4+n-1])
}

// roundtrip waits until the compositor has handled everything sent so far.
func (c *client) roundtrip() error {
	id := firstSyncID
	if c.synced {
		id = secondSyncID
	}
	c.synced = true
	if err := c.send(displayID, displaySync, id); err != nil {
		return err
	}
	for {
		object, opcode, body, err := readEvent(c.conn)
		if err != nil {
			return fmt.Errorf("waiting for the compositor: %w", err)
		}
		switch {
		case object == displayID && opcode == displayError:
			return fmt.Errorf("the compositor reports error %d on object %d: %s", uint32At(body, 4), uint32At(body, 0), stringAt(body, 8))
		case object == registryID && opcode == registryGlobal:
			c.globals[stringAt(body, 4)] = uint32At(body, 0)
		case object == seatID && opcode == seatCapabilities:
			c.capabilities = uint32At(body, 0)
		case object == id && opcode == callbackDone:
			return nil
		}
	}
}
