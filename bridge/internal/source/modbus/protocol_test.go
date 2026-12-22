package modbus

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

const testLoggerSerial = uint32(0x12345678)

func TestBuildReadRequestGoldenFrames(t *testing.T) {
	tests := []struct {
		name       string
		id         readID
		wantHex    string
		wantSHA256 string
	}{
		{
			name:       "device type canary",
			id:         deviceTypeRead,
			wantHex:    "a517001045010078563412020000000000000000000000000000010300000001840a1615",
			wantSHA256: "3455245dcace59ac9ce4ab27e09faddf8533155c3fc83e4066fda1d3b159ea0d",
		},
		{
			name:       "rated power MPPT and phases",
			id:         capabilityRead,
			wantHex:    "a51700104509007856341202000000000000000000000000000001030014000345cfba15",
			wantSHA256: "f914909771049378623608f8cc54d1ba1d6adf1e63d49b26b99ddaefb44646ef",
		},
		{
			name:       "generator port mode zero-domain gate",
			id:         generatorPortModeRead,
			wantHex:    "a51700104516007856341202000000000000000000000000000001030085000195e39a15",
			wantSHA256: "32f03196517687dc31eeb2f59ea0129d418997b6bb05d259af14ddc9e8d627de",
		},
		{
			name:       "status block 500-600",
			id:         statusBlockRead,
			wantHex:    "a517001045260078563412020000000000000000000000000000010301f40065c5efba15",
			wantSHA256: "55492c0833b3e365f1433eaa5763aff998a6881aee6bff6d63f22227ba8522a5",
		},
		{
			name:       "power block 604-708",
			id:         powerBlockRead,
			wantHex:    "a5170010452500785634120200000000000000000000000000000103025c0069444e0415",
			wantSHA256: "71899e25132d445fbc7e450b9e11b19b6f358d217288c6f26ed054e7d5dac741",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frame, err := buildReadRequest(testLoggerSerial, modbusUnitID, tt.id)
			if err != nil {
				t.Fatalf("buildReadRequest() error = %v", err)
			}
			if got := hex.EncodeToString(frame); got != tt.wantHex {
				t.Fatalf("frame = %s, want %s", got, tt.wantHex)
			}
			if got := fmt.Sprintf("%x", sha256.Sum256(frame)); got != tt.wantSHA256 {
				t.Fatalf("SHA-256 = %s, want %s", got, tt.wantSHA256)
			}
			if frame[v5RequestRTUOffset+1] != readHoldingRegisters {
				t.Fatalf("function byte = 0x%02X, want FC03", frame[v5RequestRTUOffset+1])
			}
		})
	}
}

func TestBuildReadRequestRejectsAnythingOutsideAllowlist(t *testing.T) {
	tests := []struct {
		name   string
		serial uint32
		unit   byte
		id     readID
	}{
		{name: "zero serial", serial: 0, unit: 1, id: deviceTypeRead},
		{name: "different unit", serial: testLoggerSerial, unit: 2, id: deviceTypeRead},
		{name: "unknown read ID", serial: testLoggerSerial, unit: 1, id: readID(0xFF)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := buildReadRequest(tt.serial, tt.unit, tt.id); err == nil {
				t.Fatal("buildReadRequest() error = nil")
			}
		})
	}
}

func TestRetiredReadIDsAreNotAllowlisted(t *testing.T) {
	// Numeric IDs refer to the retired per-bank reads, including 627x69.
	for _, id := range []readID{2, 3, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 21, 22, 23, 24, 25, 26, 27} {
		if _, ok := approvedReadSpec(id); ok {
			t.Fatalf("retired read ID %d is still allowlisted", id)
		}
		if _, err := buildReadRequest(testLoggerSerial, modbusUnitID, id); err == nil {
			t.Fatalf("built request for retired read ID %d", id)
		}
	}
}

func TestValidateReadRequestRejectsFC06AndChangedRangeWithValidChecksums(t *testing.T) {
	tests := []struct {
		name   string
		mutate func([]byte)
	}{
		{name: "FC06", mutate: func(frame []byte) { frame[v5RequestRTUOffset+1] = 0x06 }},
		{name: "different register", mutate: func(frame []byte) {
			binary.BigEndian.PutUint16(frame[v5RequestRTUOffset+2:v5RequestRTUOffset+4], 0x0062)
		}},
		{name: "different quantity", mutate: func(frame []byte) { binary.BigEndian.PutUint16(frame[v5RequestRTUOffset+4:v5RequestRTUOffset+6], 2) }},
	}
	for _, id := range []readID{statusBlockRead, powerBlockRead} {
		base, err := buildReadRequest(testLoggerSerial, modbusUnitID, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, tt := range tests {
			t.Run(fmt.Sprintf("%d/%s", id, tt.name), func(t *testing.T) {
				frame := append([]byte(nil), base...)
				tt.mutate(frame)
				rtu := frame[v5RequestRTUOffset : len(frame)-2]
				crc := modbusCRC(rtu[:len(rtu)-2])
				rtu[len(rtu)-2] = byte(crc)
				rtu[len(rtu)-1] = byte(crc >> 8)
				refreshOuterChecksum(frame)
				if err := validateReadRequest(frame, testLoggerSerial, modbusUnitID, id); err == nil {
					t.Fatal("validateReadRequest() accepted mutated request")
				}
			})
		}
	}
}

func TestParseReadResponse(t *testing.T) {
	want := capturedStatusWords()
	frame := makeReadResponse(t, statusBlockRead, want)
	frame[6] = 0xA7 // Logger-owned sequence metadata is intentionally not echoed.
	frame[len(frame)-2] = checksum8(frame[1 : len(frame)-2])

	values, err := parseReadResponse(frame, testLoggerSerial, modbusUnitID, statusBlockRead)
	if err != nil {
		t.Fatalf("parseReadResponse() error = %v", err)
	}
	for index := range want {
		if values[index] != want[index] {
			t.Fatalf("value[%d] = %d, want %d", index, values[index], want[index])
		}
	}
}

func TestParseSanitizedLiveCanaryResponse(t *testing.T) {
	// This is the successful live canary response with only the logger serial
	// replaced by the synthetic test serial and the outer checksum recomputed.
	// The remaining bytes, offsets, RTU payload, and logger-owned sequence byte
	// are preserved so this fixture does not depend on our response generator.
	frame, err := hex.DecodeString("a515001015014b785634120201f98b07015c1800009bd37869010302000638467615")
	if err != nil {
		t.Fatal(err)
	}
	values, err := parseReadResponse(frame, testLoggerSerial, modbusUnitID, deviceTypeRead)
	if err != nil {
		t.Fatalf("parseReadResponse() error = %v", err)
	}
	if len(values) != 1 || values[0] != expectedDeviceType {
		t.Fatalf("values = %v, want [0x%04X]", values, expectedDeviceType)
	}
}

func TestParseIndependentSanitizedPromotedResponseFixtures(t *testing.T) {
	// These synthetic wire fixtures use a test logger serial and are independent
	// of makeReadResponse and the production frame builder.
	tests := []struct {
		name     string
		id       readID
		frameHex string
		want     []uint16
	}{
		{
			name: "generator port mode", id: generatorPortModeRead,
			frameHex: "a51500101516007856341202010000000000000000000000000103020000b8446915",
			want:     []uint16{0},
		},
		{
			name: "capability", id: capabilityRead,
			frameHex: "a5190010150957785634120201000000000000000000000000010306d4c00001020323d14d15",
			want:     []uint16{0xD4C0, 0x0001, 0x0203},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frame, err := hex.DecodeString(tt.frameHex)
			if err != nil {
				t.Fatal(err)
			}
			got, err := parseReadResponse(frame, testLoggerSerial, modbusUnitID, tt.id)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("values = %d, want %d", len(got), len(tt.want))
			}
			for index := range tt.want {
				if got[index] != tt.want[index] {
					t.Fatalf("value[%d] = 0x%04X, want 0x%04X", index, got[index], tt.want[index])
				}
			}
		})
	}
}

func TestParseIndependentSanitizedPromotedExceptionFixtures(t *testing.T) {
	tests := []struct {
		id         readID
		frameHex   string
		wantSHA256 string
	}{
		{id: capabilityRead, frameHex: "a5130010150957785634120201000000000000000000000000018302c0f1e615"},
		{id: statusBlockRead, frameHex: "a5130010152600785634120201000000000000000000000000018302c0f1ac15", wantSHA256: "751292a9862f16fe5c7bdfe2717dc291b5c58c53b00da3c3c5508ec4569d53f7"},
		{id: powerBlockRead, frameHex: "a5130010152500785634120201000000000000000000000000018302c0f1ab15", wantSHA256: "140a65ac19c2d2f74e6609ff6a05a9e347b8d433b3c78b9ee71afc9b5f3124b4"},
	}
	for _, tt := range tests {
		frame, err := hex.DecodeString(tt.frameHex)
		if err != nil {
			t.Fatal(err)
		}
		if tt.wantSHA256 != "" {
			if got := fmt.Sprintf("%x", sha256.Sum256(frame)); got != tt.wantSHA256 {
				t.Fatalf("fixture SHA-256 = %s, want %s", got, tt.wantSHA256)
			}
		}
		if _, err := parseReadResponse(frame, testLoggerSerial, modbusUnitID, tt.id); err == nil || !strings.Contains(err.Error(), "modbus exception 0x02") {
			t.Fatalf("read %d error = %v", tt.id, err)
		}
	}
}

func TestParseReadResponseRejectsMutations(t *testing.T) {
	base := statusBlockWireFrame(t)
	tests := []struct {
		name   string
		mutate func([]byte)
		want   string
	}{
		{name: "start marker", mutate: func(frame []byte) { frame[0] = 0 }, want: "markers"},
		{name: "end marker", mutate: func(frame []byte) { frame[len(frame)-1] = 0 }, want: "markers"},
		{name: "length", mutate: func(frame []byte) { frame[1]++ }, want: "length mismatch"},
		{name: "outer checksum", mutate: func(frame []byte) { frame[len(frame)-2]++ }, want: "V5 response checksum"},
		{name: "control", mutate: func(frame []byte) { frame[4] = 0x47; refreshOuterChecksum(frame) }, want: "control"},
		{name: "sequence", mutate: func(frame []byte) { frame[5] = 0x44; refreshOuterChecksum(frame) }, want: "sequence"},
		{name: "serial", mutate: func(frame []byte) { frame[7] ^= 1; refreshOuterChecksum(frame) }, want: "different logger serial"},
		{name: "type", mutate: func(frame []byte) { frame[11] = 1; refreshOuterChecksum(frame) }, want: "type/status"},
		{name: "status", mutate: func(frame []byte) { frame[12] = 0; refreshOuterChecksum(frame) }, want: "type/status"},
		{name: "unit with valid CRC", mutate: func(frame []byte) { frame[25] = 2; refreshRTUAndOuterChecksums(frame) }, want: "response header"},
		{name: "function with valid CRC", mutate: func(frame []byte) { frame[26] = 4; refreshRTUAndOuterChecksums(frame) }, want: "response header"},
		{name: "byte count with valid CRC", mutate: func(frame []byte) { frame[27] = 4; refreshRTUAndOuterChecksums(frame) }, want: "response header"},
		{name: "inner CRC", mutate: func(frame []byte) { frame[len(frame)-3] ^= 1; refreshOuterChecksum(frame) }, want: "Modbus response CRC"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frame := append([]byte(nil), base...)
			tt.mutate(frame)
			_, err := parseReadResponse(frame, testLoggerSerial, modbusUnitID, statusBlockRead)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestParseReadResponseRejectsModbusException(t *testing.T) {
	frame := makeExceptionResponse(t, powerBlockRead, 0x02)
	_, err := parseReadResponse(frame, testLoggerSerial, modbusUnitID, powerBlockRead)
	if err == nil || !strings.Contains(err.Error(), "modbus exception 0x02") {
		t.Fatalf("error = %v", err)
	}
}

func TestModbusCRCVector(t *testing.T) {
	raw, err := hex.DecodeString("010302b80004")
	if err != nil {
		t.Fatal(err)
	}
	if got := modbusCRC(raw); got != 0x94C5 {
		t.Fatalf("CRC = 0x%04X, want 0x94C5", got)
	}
}

func FuzzParseReadResponseDoesNotPanic(f *testing.F) {
	f.Add(makeReadResponseForFuzz(statusBlockRead, capturedStatusWords()))
	f.Add(makeReadResponseForFuzz(powerBlockRead, make([]uint16, 105)))
	f.Add([]byte{0xA5, 0xFF, 0xFF})
	f.Fuzz(func(t *testing.T, frame []byte) {
		_, _ = parseReadResponse(frame, testLoggerSerial, modbusUnitID, statusBlockRead)
		_, _ = parseReadResponse(frame, testLoggerSerial, modbusUnitID, powerBlockRead)
	})
}

func makeReadResponse(t *testing.T, id readID, values []uint16) []byte {
	t.Helper()
	spec, ok := approvedReadSpec(id)
	if !ok {
		t.Fatalf("unknown read ID %d", id)
	}
	if len(values) != int(spec.quantity) {
		t.Fatalf("response values = %d, want %d", len(values), spec.quantity)
	}
	return makeReadResponseForFuzz(id, values)
}

func makeReadResponseForFuzz(id readID, values []uint16) []byte {
	rtu := make([]byte, 5+len(values)*2)
	rtu[0] = modbusUnitID
	rtu[1] = readHoldingRegisters
	rtu[2] = byte(len(values) * 2)
	for index, value := range values {
		binary.BigEndian.PutUint16(rtu[3+index*2:5+index*2], value)
	}
	crc := modbusCRC(rtu[:len(rtu)-2])
	rtu[len(rtu)-2] = byte(crc)
	rtu[len(rtu)-1] = byte(crc >> 8)
	return wrapResponseRTU(id, rtu)
}

func makeExceptionResponse(t *testing.T, id readID, code byte) []byte {
	t.Helper()
	rtu := []byte{modbusUnitID, readHoldingRegisters | 0x80, code, 0, 0}
	crc := modbusCRC(rtu[:3])
	rtu[3] = byte(crc)
	rtu[4] = byte(crc >> 8)
	return wrapResponseRTU(id, rtu)
}

func wrapResponseRTU(id readID, rtu []byte) []byte {
	spec, ok := approvedReadSpec(id)
	if !ok {
		panic("test helper received unknown read ID")
	}
	frame := make([]byte, v5ResponseRTUOffset+len(rtu)+2)
	frame[0] = 0xA5
	binary.LittleEndian.PutUint16(frame[1:3], uint16(len(frame)-13))
	frame[3] = 0x10
	frame[4] = 0x15
	frame[5] = spec.sequence
	frame[6] = 0x4B
	binary.LittleEndian.PutUint32(frame[7:11], testLoggerSerial)
	frame[11] = 0x02
	frame[12] = 0x01
	copy(frame[v5ResponseRTUOffset:], rtu)
	frame[len(frame)-2] = checksum8(frame[1 : len(frame)-2])
	frame[len(frame)-1] = 0x15
	return frame
}

func refreshOuterChecksum(frame []byte) {
	frame[len(frame)-2] = checksum8(frame[1 : len(frame)-2])
}

func refreshRTUAndOuterChecksums(frame []byte) {
	rtu := frame[v5ResponseRTUOffset : len(frame)-2]
	crc := modbusCRC(rtu[:len(rtu)-2])
	rtu[len(rtu)-2] = byte(crc)
	rtu[len(rtu)-1] = byte(crc >> 8)
	refreshOuterChecksum(frame)
}
