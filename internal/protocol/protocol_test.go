package protocol

import (
	"bytes"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	cases := []struct {
		name  string
		frame []byte
		want  Frame
	}{
		{"register", AppendRegister(nil, "abc"), Frame{Type: TypeRegister, Payload: []byte("abc")}},
		{"register ok", AppendRegisterOK(nil), Frame{Type: TypeRegisterOK}},
		{"rejected", AppendRejected(nil), Frame{Type: TypeRejected}},
		{"data", AppendData(nil, 0xDEADBEEF, []byte{1, 2, 3}), Frame{Type: TypeData, ClientID: 0xDEADBEEF, Payload: []byte{1, 2, 3}}},
		{"empty data", AppendData(nil, 7, nil), Frame{Type: TypeData, ClientID: 7, Payload: []byte{}}},
		{"client gone", AppendClientGone(nil, 42), Frame{Type: TypeClientGone, ClientID: 42}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Parse(c.frame)
			if err != nil {
				t.Fatal(err)
			}
			if got.Type != c.want.Type || got.ClientID != c.want.ClientID || !bytes.Equal(got.Payload, c.want.Payload) {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestInvalid(t *testing.T) {
	cases := map[string][]byte{
		"empty":          nil,
		"wrong magic":    []byte("XXXX\x02"),
		"unknown type":   []byte("CCR1\x09"),
		"short data":     []byte("CCR1\x03\x00\x01"),
		"empty register": []byte("CCR1\x01"),
		"short gone":     []byte("CCR1\x04\x00"),
		"magic only":     []byte("CCR1"),
	}

	for name, b := range cases {
		if _, err := Parse(b); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
