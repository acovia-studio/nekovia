package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestVarIntRoundTrip(t *testing.T) {
	values := []int32{
		0, 1, 2, 127, 128, 255, 256, 25565, 1 << 20,
		2147483647, -1, -2147483648,
	}

	for _, value := range values {
		var buffer bytes.Buffer
		if err := writeVarInt(&buffer, value); err != nil {
			t.Fatalf("write %d: %v", value, err)
		}

		got, err := readVarInt(&buffer)
		if err != nil {
			t.Fatalf("read %d: %v", value, err)
		}

		if got != value {
			t.Fatalf("read %d, want %d", got, value)
		}

		if buffer.Len() != 0 {
			t.Fatalf("read %d left %d bytes", value, buffer.Len())
		}
	}
}

func TestVarIntRejectsOverflow(t *testing.T) {
	_, err := readVarInt(bytes.NewReader([]byte{0x80, 0x80, 0x80, 0x80, 0x10}))
	if !errors.Is(err, errVarIntTooBig) {
		t.Fatalf("got %v, want %v", err, errVarIntTooBig)
	}

	_, err = readVarInt(bytes.NewReader([]byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x01}))
	if !errors.Is(err, errVarIntTooBig) {
		t.Fatalf("got %v, want %v", err, errVarIntTooBig)
	}
}

func TestVarIntEncoding(t *testing.T) {
	tests := []struct {
		value int32
		want  []byte
	}{
		{0, []byte{0x00}},
		{1, []byte{0x01}},
		{127, []byte{0x7f}},
		{128, []byte{0x80, 0x01}},
		{255, []byte{0xff, 0x01}},
		{25565, []byte{0xdd, 0xc7, 0x01}},
		{1 << 20, []byte{0x80, 0x80, 0x40}},
		{2147483647, []byte{0xff, 0xff, 0xff, 0xff, 0x07}},
		{-1, []byte{0xff, 0xff, 0xff, 0xff, 0x0f}},
		{-2147483648, []byte{0x80, 0x80, 0x80, 0x80, 0x08}},
	}

	for _, test := range tests {
		var buffer bytes.Buffer
		if err := writeVarInt(&buffer, test.value); err != nil {
			t.Fatalf("write %d: %v", test.value, err)
		}

		if !bytes.Equal(buffer.Bytes(), test.want) {
			t.Fatalf("write %d: got %x, want %x", test.value, buffer.Bytes(), test.want)
		}
	}
}

func TestStringRoundTrip(t *testing.T) {
	var buffer bytes.Buffer
	if err := writeString(&buffer, "Nekovia server", 255); err != nil {
		t.Fatal(err)
	}

	got, err := readString(&buffer, 255)
	if err != nil {
		t.Fatal(err)
	}

	if got != "Nekovia server" {
		t.Fatalf("got %q", got)
	}
}

func TestStringRejectsOverlongValue(t *testing.T) {
	var buffer bytes.Buffer
	if err := writeString(&buffer, strings.Repeat("a", 11), 10); err == nil {
		t.Fatal("expected an error")
	}
}

func TestPacketRoundTrip(t *testing.T) {
	payload := []byte{0x00, 0x7f, 0x80, 0xff}

	var buffer bytes.Buffer
	if err := writePacket(&buffer, payload); err != nil {
		t.Fatal(err)
	}

	got, err := readPacket(&buffer)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(got, payload) {
		t.Fatalf("got %x, want %x", got, payload)
	}
}

func TestReadPacketRejectsEmptyFrame(t *testing.T) {
	var buffer bytes.Buffer
	if err := writePacket(&buffer, nil); err != nil {
		t.Fatal(err)
	}

	if _, err := readPacket(&buffer); err == nil {
		t.Fatal("expected an error")
	}
}

func makeHandshakePayload(protocol int32, address string, port uint16, nextState int32) []byte {
	var payload bytes.Buffer

	_ = writeVarInt(&payload, 0)
	_ = writeVarInt(&payload, protocol)
	_ = writeString(&payload, address, maxHandshakeHostSize)
	payload.Write([]byte{byte(port >> 8), byte(port)})
	_ = writeVarInt(&payload, nextState)

	return payload.Bytes()
}

func makeLoginStartPayload(name string) []byte {
	var payload bytes.Buffer

	_ = writeVarInt(&payload, 0)
	_ = writeString(&payload, name, maxPlayerNameLength)

	return payload.Bytes()
}

func TestParseLoginStart(t *testing.T) {
	payload := append(makeLoginStartPayload("Steve"), bytes.Repeat([]byte{0xaa}, 16)...)

	name, err := parseLoginStart(payload)
	if err != nil {
		t.Fatal(err)
	}

	if name != "Steve" {
		t.Fatalf("name %q", name)
	}
}

func TestParseLoginStartRejectsInvalidPacket(t *testing.T) {
	var wrongPacket bytes.Buffer
	_ = writeVarInt(&wrongPacket, 1)
	_ = writeString(&wrongPacket, "Steve", maxPlayerNameLength)

	tests := []struct {
		name    string
		payload []byte
	}{
		{name: "wrong packet", payload: wrongPacket.Bytes()},
		{name: "long name", payload: makeLoginStartPayload(strings.Repeat("a", maxPlayerNameLength+1))},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := parseLoginStart(test.payload); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestParseHandshake(t *testing.T) {
	payload := makeHandshakePayload(769, "mc.example.com", 25565, 1)

	handshake, err := parseHandshake(payload)
	if err != nil {
		t.Fatal(err)
	}

	if handshake.Protocol != 769 {
		t.Fatalf("protocol %d", handshake.Protocol)
	}

	if handshake.Address != "mc.example.com" {
		t.Fatalf("address %q", handshake.Address)
	}

	if handshake.NextState != 1 {
		t.Fatalf("next state %d", handshake.NextState)
	}
}

func TestParseHandshakeAllowsTransferState(t *testing.T) {
	payload := makeHandshakePayload(769, "mc.example.com", 25565, 3)

	handshake, err := parseHandshake(payload)
	if err != nil {
		t.Fatal(err)
	}

	if handshake.NextState != 3 {
		t.Fatalf("next state %d", handshake.NextState)
	}
}

func TestParseHandshakeRejectsInvalidState(t *testing.T) {
	payload := makeHandshakePayload(769, "mc.example.com", 25565, 4)

	if _, err := parseHandshake(payload); err == nil {
		t.Fatal("expected an error")
	}
}

func TestParseHandshakeLongHost(t *testing.T) {
	address := "play.example.com?" + strings.Repeat("a", 300) + "=1"
	payload := makeHandshakePayload(769, address, 25565, 1)

	handshake, err := parseHandshake(payload)
	if err != nil {
		t.Fatal(err)
	}

	if handshake.Address != address {
		t.Fatalf("address %q", handshake.Address)
	}
}
