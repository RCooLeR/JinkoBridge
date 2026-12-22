package modbus

import (
	"bytes"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
)

// The target returned all 105 words in one FC03 reply on 2026-12-20 at 10:53:23 UTC.
func capturedPowerWords() []uint16 {
	return []uint16{
		63774, 63768, 63777, 60247, 0, 4995, 731, 757, 773, 704,
		729, 752, 63799, 63796, 63790, 60313, 0, 976, 63799, 63796,
		63790, 60313, 0, 2409, 2374, 2397, 740, 760, 880, 1738,
		1731, 2047, 5516, 5528, 4995, 64539, 0, 0, 288, 227,
		2439, 2396, 2406, 0, 0, 0, 0, 0, 301, 293,
		293, 4995, 0, 0, 0, 0, 0, 0, 0, 0,
		0, 0, 0, 0, 0, 0, 0, 0, 299, 290,
		0, 0, 3957, 74, 4185, 69, 0, 5, 0, 5,
		0, 0, 0, 65535, 65535, 65535, 65535, 0, 0, 0,
		0, 0, 0, 0, 0, 0, 65535, 65535, 65535, 65535,
		0, 65535, 65535, 65535, 65535,
	}
}

func TestPowerBlockCapturedMeasurements(t *testing.T) {
	// UPS and direct-load totals are independent measurements.
	words := capturedPowerWords()
	frame := makeReadResponse(t, powerBlockRead, words)
	parsed, err := parseReadResponse(frame, testLoggerSerial, modbusUnitID, powerBlockRead)
	if err != nil || !slices.Equal(parsed, words) {
		t.Fatalf("captured payload round trip = %v/%v", parsed, err)
	}
	responses := baselineMetadataTestResponses(t)
	index := slices.Index(fetchReadPlan(true, false), powerBlockRead)
	if index < 0 {
		t.Fatal("power block missing from fetch plan")
	}
	responses[index] = frame
	dialer := &scriptedDialer{responses: responses}
	client, err := newClient(testModbusConfig(), dialer.DialContext)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := client.Fetch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	values := coherenceMetricValues(t, snapshot)
	for key, want := range map[string]float64{
		"GS_A": -1762, "GS_B": -1768, "GS_C": -1759, "GS_T": -5289,
		"PG_F1": 49.95, "G_C_L1": 7.31, "G_C_L2": 7.57, "G_C_L3": 7.73,
		"JINKO_MODBUS_R613_EXTERNAL_CT_L1_CURRENT": 7.04,
		"JINKO_MODBUS_R614_EXTERNAL_CT_L2_CURRENT": 7.29,
		"JINKO_MODBUS_R615_EXTERNAL_CT_L3_CURRENT": 7.52,
		"CT1_P_E": -1737, "CT2_P_E": -1740, "CT3_P_E": -1746, "CT_T_E": -5223,
		"G_P_L1": -1737, "G_P_L2": -1740, "G_P_L3": -1746, "PG_Pt1": -5223,
		"AV1": 240.9, "AV2": 237.4, "AV3": 239.7,
		"AC1": 7.4, "AC2": 7.6, "AC3": 8.8, "A_Fo1": 49.95,
		"INV_O_P_L1": 1738, "INV_O_P_L2": 1731, "INV_O_P_L3": 2047, "INV_O_P_T": 5516,
		"C_P_L1": 0, "C_P_L2": 0, "C_P_L3": 288, "UPS_P": 227,
		"C_V_L1": 243.9, "C_V_L2": 239.6, "C_V_L3": 240.6,
		"LPP_A": 0, "LPP_B": 0, "LPP_C": 301, "E_Puse_t1": 293, "L_F": 49.95,
		"GEN_P_T": 0, "DP1": 2990, "DP2": 2900, "S_P_T": 5890,
		"DV1": 395.7, "DV2": 418.5, "DC1": 7.4, "DC2": 6.9,
	} {
		if got, ok := values[key]; !ok || got != want {
			t.Fatalf("captured %s = %v/%t, want %v", key, got, ok, want)
		}
	}
}

// Preserve the negative output sample from the 2026-12-04 target capture at
// decoder level without enabling the retired 627x69 request.
func TestCapturedNegativeOutputScalarsAndPowers(t *testing.T) {
	low := []uint16{2328, 2307, 2350, 65526, 65516, 60, 65478, 65459, 111, 65512, 270, 5004}
	high := []uint16{65535, 65535, 0, 65535, 0}
	scalars, err := decodeOutputScalars(low)
	if err != nil || scalars.voltages != [3]float64{232.8, 230.7, 235} ||
		scalars.currents != [3]float64{-0.1, -0.2, 0.6} || scalars.frequencyHz != 50.04 {
		t.Fatalf("captured output scalars = %#v/%v", scalars, err)
	}
	powers, err := decodeOutputActivePowers(low, high)
	if err != nil || powers != [4]float64{-58, -77, 111, -24} {
		t.Fatalf("captured output powers = %v/%v", powers, err)
	}
}

// Synthetic full-size wire oracle; no payload is claimed as a live sample.
const powerBlockWireHex = "a5e5001015254b7856341202010000000000000000000000000103d20000000100020003000400050006000700080009000a000b000c000d000e000f0010001100120013001400150016001700180019001a001b001c001d001e001f0020002100220023002400250026002700280029002a002b002c002d002e002f0030003100320033003400350036003700380039003a003b003c003d003e003f0040004100420043004400450046004700480049004a004b004c004d004e004f0050005100520053005400550056005700580059005a005b005c005d005e005f006000610062006300640065006600670068a2dc3915"

func powerBlockWireFrame(t *testing.T) []byte {
	t.Helper()
	frame, err := hex.DecodeString(powerBlockWireHex)
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

func TestPowerBlockFullSizeWireResponse(t *testing.T) {
	frame := powerBlockWireFrame(t)
	if len(frame) != 242 {
		t.Fatalf("frame length = %d, want 242", len(frame))
	}
	values, err := parseReadResponse(frame, testLoggerSerial, modbusUnitID, powerBlockRead)
	if err != nil {
		t.Fatal(err)
	}
	if len(values) != 105 {
		t.Fatalf("words = %d, want 105", len(values))
	}
	for i, value := range values {
		if value != uint16(i) {
			t.Fatalf("word %d = %d", i, value)
		}
	}
}

func TestPowerBlockRejectsInvalidAndRetiredReplies(t *testing.T) {
	tests := []struct {
		name   string
		mutate func([]byte)
	}{
		{"CRC", func(f []byte) { f[len(f)-4] ^= 1; refreshOuterChecksum(f) }},
		{"length", func(f []byte) { f[1]--; refreshOuterChecksum(f) }},
		{"identity", func(f []byte) { f[7] ^= 1; refreshOuterChecksum(f) }},
		{"sequence", func(f []byte) { f[5] = 0x24; refreshOuterChecksum(f) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frame := powerBlockWireFrame(t)
			tt.mutate(frame)
			if values, err := parseReadResponse(frame, testLoggerSerial, modbusUnitID, powerBlockRead); err == nil || len(values) != 0 {
				t.Fatalf("invalid reply returned %v/%v", values, err)
			}
		})
	}
	// The prior 627x69 frame and shorter replies cannot satisfy this read,
	// even with the current sequence and a valid outer checksum.
	for _, old := range []string{
		"a59d001015244b78563412020100000000000000000000000001038a0000000100020003000400050006000700080009000a000b000c000d000e000f0010001100120013001400150016001700180019001a001b001c001d001e001f0020002100220023002400250026002700280029002a002b002c002d002e002f0030003100320033003400350036003700380039003a003b003c003d003e003f004000410042004300449e7a1815",
		"a51b00101512007856341202010000000000000000000000000103080013002200f8012d0f6d4c15",
		"a51d001015135778563412020100000000000000000000000001030a13880000ffff12348000f6476d15",
		"a52b0010150e5778563412020100000000000000000000000001031809550969093a017c017c01cc036f037304440b260b261383844bb915",
		"a51d0010150f4b78563412020100000000000000000000000001030affffffff00000000ffff150ada15",
	} {
		frame, err := hex.DecodeString(old)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseReadResponse(frame, testLoggerSerial, modbusUnitID, powerBlockRead); err == nil {
			t.Fatal("accepted retired power reply")
		}
		frame[5] = 0x25
		refreshOuterChecksum(frame)
		if _, err := parseReadResponse(frame, testLoggerSerial, modbusUnitID, powerBlockRead); err == nil {
			t.Fatal("accepted short reply with current sequence")
		}
	}
}

func TestPowerBlockFragmentedFrameWithHeartbeat(t *testing.T) {
	frame := powerBlockWireFrame(t)
	stream := bytes.Join([][]byte{makeHeartbeatTestFrame(), frame}, nil)
	conn := &memoryConn{reader: &oneByteReader{reader: bytes.NewReader(stream)}}
	session := openHeartbeatTestSession(t, conn)
	// Establish the prior approved plan position without adding unrelated wire data.
	plan := fetchReadPlan(true, false)
	for i, id := range plan {
		if id == powerBlockRead {
			session.next = i
			break
		}
	}
	values, err := session.readApproved(powerBlockRead)
	if err != nil {
		t.Fatal(err)
	}
	want := make([]uint16, 105)
	for i := range want {
		want[i] = uint16(i)
	}
	if !slices.Equal(values, want) {
		t.Fatalf("values = %v", values)
	}
	assertHeartbeatTestWrites(t, conn, powerBlockRead)
}

func TestPowerBlockRejectsRetiredSeparateRequests(t *testing.T) {
	for _, old := range []string{
		"a517001045240078563412020000000000000000000000000000010302730045745a3215",
		"a5170010451200785634120200000000000000000000000000000103028a0004645be715",
		"a5170010451300785634120200000000000000000000000000000103028f0005b59a7e15",
		"a5170010450e007856341202000000000000000000000000000001030273000cb5ac7615",
		"a5170010450f0078563412020000000000000000000000000000010302b3000575965a15",
	} {
		frame, err := hex.DecodeString(old)
		if err != nil {
			t.Fatal(err)
		}
		if err := validateReadRequest(frame, testLoggerSerial, modbusUnitID, powerBlockRead); err == nil {
			t.Fatal("accepted retired power request")
		}
		frame[5] = 0x25
		refreshOuterChecksum(frame)
		if err := validateReadRequest(frame, testLoggerSerial, modbusUnitID, powerBlockRead); err == nil {
			t.Fatal("accepted retired register range with current sequence")
		}
	}
}

func TestPowerBlockFrameBoundRejectsOneByteOverMaximum(t *testing.T) {
	if maxV5FrameLength != 242 {
		t.Fatalf("frame bound = %d, want 242", maxV5FrameLength)
	}
	// A 230-byte advertised payload implies a 243-byte complete frame.
	reader := bytes.NewReader([]byte{0xA5, 0xE6, 0x00})
	if _, err := readOneV5Frame(reader); err == nil || !strings.Contains(err.Error(), "refusing V5 response length 243") {
		t.Fatalf("expected frame bound rejection before reading the payload, got %v", err)
	}
}
