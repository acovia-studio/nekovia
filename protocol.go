package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	maxPacketSize        = 1 << 20
	maxStringSize        = 32767
	maxHandshakeHostSize = 1024
	maxPlayerNameLength  = 16
)

const (
	stateStatus   int32 = 1
	stateLogin    int32 = 2
	stateTransfer int32 = 3
)

var errVarIntTooBig = errors.New("minecraft: variable integer is too big")

type Handshake struct {
	Protocol  int32
	Address   string
	Port      uint16
	NextState int32
}

func readVarInt(reader io.Reader) (int32, error) {
	var (
		value uint32
		buf   [1]byte
	)

	for index := 0; index < 5; index++ {
		if _, err := io.ReadFull(reader, buf[:]); err != nil {
			return 0, err
		}

		if index == 4 && buf[0] > 0x0f {
			return 0, errVarIntTooBig
		}

		value |= uint32(buf[0]&0x7f) << (7 * index)

		if buf[0]&0x80 == 0 {
			return int32(value), nil
		}
	}

	return 0, errVarIntTooBig
}

func writeVarInt(writer io.Writer, value int32) error {
	var encoded [5]byte

	return writeAll(writer, appendVarInt(encoded[:0], value))
}

func appendVarInt(buffer []byte, value int32) []byte {
	var encoded [5]byte
	size := binary.PutUvarint(encoded[:], uint64(uint32(value)))

	return append(buffer, encoded[:size]...)
}

func readBytesString(reader io.Reader, limit int) ([]byte, error) {
	length, err := readVarInt(reader)
	if err != nil {
		return nil, err
	}

	if length < 0 || int(length) > limit {
		return nil, fmt.Errorf("minecraft: string length %d is out of range", length)
	}

	data := make([]byte, length)
	if _, err := io.ReadFull(reader, data); err != nil {
		return nil, err
	}

	return data, nil
}

func readString(reader io.Reader, limit int) (string, error) {
	data, err := readBytesString(reader, limit)
	if err != nil {
		return "", err
	}

	return string(data), nil
}

func writeBytesString(writer io.Writer, value []byte, limit int) error {
	if len(value) > limit {
		return fmt.Errorf("minecraft: string length %d is out of range", len(value))
	}

	if err := writeVarInt(writer, int32(len(value))); err != nil {
		return err
	}

	return writeAll(writer, value)
}

func writeString(writer io.Writer, value string, limit int) error {
	return writeBytesString(writer, []byte(value), limit)
}

func varIntLen(value int32) int {
	length := 1

	for v := uint32(value); v >= 0x80; v >>= 7 {
		length++
	}

	return length
}

func readPacketLength(reader io.Reader) (int32, error) {
	length, err := readVarInt(reader)
	if err != nil {
		return 0, err
	}

	if length <= 0 || length > maxPacketSize {
		return 0, fmt.Errorf("minecraft: invalid packet length %d", length)
	}

	return length, nil
}

func readPacket(reader io.Reader) ([]byte, error) {
	length, err := readPacketLength(reader)
	if err != nil {
		return nil, err
	}

	payload := make([]byte, length)
	if _, err := io.ReadFull(reader, payload); err != nil {
		return nil, err
	}

	return payload, nil
}

func readPacketFrame(reader io.Reader) ([]byte, []byte, error) {
	var header bytes.Buffer

	length, err := readPacketLength(io.TeeReader(reader, &header))
	if err != nil {
		return nil, nil, err
	}

	frame := make([]byte, header.Len()+int(length))
	copy(frame, header.Bytes())

	payload := frame[header.Len():]
	if _, err := io.ReadFull(reader, payload); err != nil {
		return nil, nil, err
	}

	return frame, payload, nil
}

func writePacket(writer io.Writer, payload []byte) error {
	var frame bytes.Buffer
	if err := writeVarInt(&frame, int32(len(payload))); err != nil {
		return err
	}

	frame.Write(payload)

	return writeAll(writer, frame.Bytes())
}

func buildStringPacket(packetID byte, value []byte, limit int) ([]byte, error) {
	if len(value) > limit {
		return nil, fmt.Errorf("minecraft: string length %d is out of range", len(value))
	}

	payloadLength := 1 + varIntLen(int32(len(value))) + len(value)
	frame := make([]byte, 0, varIntLen(int32(payloadLength))+payloadLength)
	frame = appendVarInt(frame, int32(payloadLength))
	frame = append(frame, packetID)
	frame = appendVarInt(frame, int32(len(value)))
	frame = append(frame, value...)

	return frame, nil
}

func writeStringPacket(writer io.Writer, packetID byte, value []byte, limit int) error {
	packet, err := buildStringPacket(packetID, value, limit)
	if err != nil {
		return err
	}

	return writeAll(writer, packet)
}

func parseLoginStart(payload []byte) (string, error) {
	reader := bytes.NewReader(payload)

	packetID, err := readVarInt(reader)
	if err != nil {
		return "", err
	}

	if packetID != 0 {
		return "", fmt.Errorf("minecraft: unexpected login packet %d", packetID)
	}

	return readString(reader, maxPlayerNameLength)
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

	address, err := readString(reader, maxHandshakeHostSize)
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

	switch nextState {
	case stateStatus, stateLogin, stateTransfer:
	default:
		return Handshake{}, fmt.Errorf("minecraft: unsupported next state %d", nextState)
	}

	return Handshake{
		Protocol:  protocol,
		Address:   address,
		Port:      binary.BigEndian.Uint16(port[:]),
		NextState: nextState,
	}, nil
}

func writeAll(writer io.Writer, datas ...[]byte) error {
	for _, data := range datas {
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
	}

	return nil
}
