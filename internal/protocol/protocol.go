// Package protocol defines the frames sent over the UDP tunnel between the relay and the game of the player
// hosting a session.
//
// Every frame starts with the four bytes "CCR1" and a type byte. Numbers are big-endian.
//
//	Host to relay:
//	  REGISTER     "CCR1" 0x01 <host token>          sent every few seconds; also keeps the session alive
//	  DATA         "CCR1" 0x03 <client id u32> <game packet>
//	Relay to host:
//	  REGISTER_OK  "CCR1" 0x02
//	  DATA         "CCR1" 0x03 <client id u32> <game packet>
//	  CLIENT_GONE  "CCR1" 0x04 <client id u32>
//	  REJECTED     "CCR1" 0x05                       the token names no session; the host should stop
package protocol

import (
	"encoding/binary"
	"errors"
)

// Magic starts every frame.
const Magic = "CCR1"

// Type says what a frame is.
type Type byte

const (
	TypeRegister   Type = 0x01
	TypeRegisterOK Type = 0x02
	TypeData       Type = 0x03
	TypeClientGone Type = 0x04
	TypeRejected   Type = 0x05
)

// HeaderSize is the size of the magic and the type byte.
const HeaderSize = len(Magic) + 1

// DataHeaderSize is the size of everything in a DATA frame before the game packet.
const DataHeaderSize = HeaderSize + 4

// MaxPacket is the largest game packet the relay forwards. Unreal's packets are at most about 1 KB.
const MaxPacket = 2048 - DataHeaderSize

// ErrInvalid is returned for frames that are too short, have the wrong magic or an unknown type.
var ErrInvalid = errors.New("invalid frame")

// Frame is a decoded frame. Payload points into the buffer that was parsed.
type Frame struct {
	Type     Type
	ClientID uint32
	// Payload is the host token for REGISTER and the game packet for DATA.
	Payload []byte
}

// Parse decodes a frame.
func Parse(b []byte) (Frame, error) {
	if len(b) < HeaderSize || string(b[:len(Magic)]) != Magic {
		return Frame{}, ErrInvalid
	}

	f := Frame{Type: Type(b[len(Magic)])}
	rest := b[HeaderSize:]

	switch f.Type {
	case TypeRegister:
		if len(rest) == 0 {
			return Frame{}, ErrInvalid
		}
		f.Payload = rest
	case TypeRegisterOK, TypeRejected:
	case TypeData, TypeClientGone:
		if len(rest) < 4 {
			return Frame{}, ErrInvalid
		}
		f.ClientID = binary.BigEndian.Uint32(rest)
		if f.Type == TypeData {
			f.Payload = rest[4:]
		}
	default:
		return Frame{}, ErrInvalid
	}

	return f, nil
}

func appendHeader(dst []byte, t Type) []byte {
	return append(append(dst, Magic...), byte(t))
}

// AppendRegister appends a REGISTER frame to dst.
func AppendRegister(dst []byte, token string) []byte {
	return append(appendHeader(dst, TypeRegister), token...)
}

// AppendRegisterOK appends a REGISTER_OK frame to dst.
func AppendRegisterOK(dst []byte) []byte {
	return appendHeader(dst, TypeRegisterOK)
}

// AppendRejected appends a REJECTED frame to dst.
func AppendRejected(dst []byte) []byte {
	return appendHeader(dst, TypeRejected)
}

// AppendData appends a DATA frame to dst.
func AppendData(dst []byte, clientID uint32, packet []byte) []byte {
	dst = binary.BigEndian.AppendUint32(appendHeader(dst, TypeData), clientID)
	return append(dst, packet...)
}

// AppendClientGone appends a CLIENT_GONE frame to dst.
func AppendClientGone(dst []byte, clientID uint32) []byte {
	return binary.BigEndian.AppendUint32(appendHeader(dst, TypeClientGone), clientID)
}
