package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	maxPacketSize = 1 << 20
	maxStringSize = 32767
)

var errVarIntTooBig = errors.New("minecraft: variable integer is too big")

// Handshake is the first packet of every modern Minecraft connection.
type Handshake struct {
	Protocol  int32
	Address   string
	Port      uint16
	NextState int32
}

func readVarInt(reader io.Reader) (int32, error) {
	var value uint32

	for index := 0; index < 5; index++ {
		var buffer [1]byte
		if _, err := io.ReadFull(reader, buffer[:]); err != nil {
			return 0, err
		}

		if index == 4 && buffer[0] > 0x0f {
			return 0, errVarIntTooBig
		}

		value |= uint32(buffer[0]&0x7f) << (7 * index)
		if buffer[0]&0x80 == 0 {
			return int32(value), nil
		}
	}

	return 0, errVarIntTooBig
}

func writeVarInt(writer io.Writer, value int32) error {
	remaining := uint32(value)

	for {
		if remaining&^0x7f == 0 {
			return writeAll(writer, []byte{byte(remaining)})
		}

		if err := writeAll(writer, []byte{byte(remaining&0x7f | 0x80)}); err != nil {
			return err
		}

		remaining >>= 7
	}
}

func readString(reader io.Reader, limit int) (string, error) {
	length, err := readVarInt(reader)
	if err != nil {
		return "", err
	}

	if length < 0 || int(length) > limit {
		return "", fmt.Errorf("minecraft: string length %d is out of range", length)
	}

	data := make([]byte, length)
	if _, err := io.ReadFull(reader, data); err != nil {
		return "", err
	}

	return string(data), nil
}

func writeString(writer io.Writer, value string, limit int) error {
	if len(value) > limit {
		return fmt.Errorf("minecraft: string length %d is out of range", len(value))
	}

	if err := writeVarInt(writer, int32(len(value))); err != nil {
		return err
	}

	return writeAll(writer, []byte(value))
}

func readPacket(reader io.Reader) ([]byte, error) {
	length, err := readVarInt(reader)
	if err != nil {
		return nil, err
	}

	if length <= 0 || length > maxPacketSize {
		return nil, fmt.Errorf("minecraft: invalid packet length %d", length)
	}

	payload := make([]byte, length)
	if _, err := io.ReadFull(reader, payload); err != nil {
		return nil, err
	}

	return payload, nil
}

func writePacket(writer io.Writer, payload []byte) error {
	var frame bytes.Buffer
	if err := writeVarInt(&frame, int32(len(payload))); err != nil {
		return err
	}

	frame.Write(payload)

	return writeAll(writer, frame.Bytes())
}

func parseHandshake(payload []byte) (Handshake, error) {
	reader := bytes.NewReader(payload)

	packetID, err := readVarInt(reader)
	if err != nil {
		return Handshake{}, err
	}

	if packetID != 0 {
		return Handshake{}, fmt.Errorf("minecraft: unexpected handshake packet %d", packetID)
	}

	protocol, err := readVarInt(reader)
	if err != nil {
		return Handshake{}, err
	}

	address, err := readString(reader, 255)
	if err != nil {
		return Handshake{}, err
	}

	var port [2]byte
	if _, err := io.ReadFull(reader, port[:]); err != nil {
		return Handshake{}, err
	}

	nextState, err := readVarInt(reader)
	if err != nil {
		return Handshake{}, err
	}

	if nextState != 1 && nextState != 2 && nextState != 3 {
		return Handshake{}, fmt.Errorf("minecraft: unsupported next state %d", nextState)
	}

	return Handshake{
		Protocol:  protocol,
		Address:   address,
		Port:      binary.BigEndian.Uint16(port[:]),
		NextState: nextState,
	}, nil
}

func writeAll(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		written, err := writer.Write(data)
		if err != nil {
			return err
		}

		if written == 0 {
			return io.ErrShortWrite
		}

		data = data[written:]
	}

	return nil
}
