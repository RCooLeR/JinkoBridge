package modbus

import (
	"bytes"
	"encoding/hex"
	"slices"
	"testing"
)

// The one-shot FC03 response from the target on 2026-12-20 at 11:02:50 UTC.
// Only register values are retained. Identity and framing use synthetic data.
func capturedStatusWords() []uint16 {
	return []uint16{
		2, 0, 0, 0, 0, 0, 0, 0, 41501, 35746,
		0, 0, 40, 0, 1, 0, 1299, 0, 1293, 0,
		4, 6, 3602, 0, 18625, 0, 4, 3938, 0, 9,
		0, 0, 0, 0, 22764, 0, 0, 0, 0, 0,
		1250, 1234, 0, 0, 0, 65535, 0, 0, 0, 0,
		2048, 1, 7, 0, 0, 0, 0, 0, 0, 3,
		15, 2670, 2642, 2000, 1, 1, 0, 500, 3, 9,
		1, 4450, 6229, 0, 1991, 6158, 2200, 14044, 100, 6117,
		768, 383, 15000, 2, 0, 0, 1090, 6158, 100, 0,
		65533, 65531, 37, 0, 65446, 0, 0, 0, 2372, 2303,
		2374,
	}
}

func TestStatusBlockCapturedMeasurementsInFourReadPoll(t *testing.T) {
	cfg := testModbusConfig()
	cfg.MetadataEnabled = true
	responses := enabledMetadataTestResponses(t)
	plan := fetchReadPlan(true, true)
	// Select the verified whole-kWh firmware tuple for the December sample.
	for id, words := range map[readID][]uint16{
		protocolVersionRead: {0x0105},
		firmwareWordsRead:   {0x3001, 0x1133, 0, 0x2001, 0xC048},
	} {
		i := slices.Index(plan, id)
		if i < 0 {
			t.Fatalf("read %d missing from fetch plan", id)
		}
		responses[i] = makeReadResponse(t, id, words)
	}
	// Replay the two separately captured blocks after the profile has been
	// cached. The heartbeat must not consume a request or shift the frames.
	steady := [][]byte{
		makeReadResponse(t, generatorPortModeRead, []uint16{0}),
		makeReadResponse(t, bmsMirrorsRead, capturedBMSMirrorWords()),
		append(makeHeartbeatTestFrame(), makeReadResponse(t, statusBlockRead, capturedStatusWords())...),
		makeReadResponse(t, powerBlockRead, capturedPowerWords()),
	}
	dialer := &scriptedDialer{responses: append(responses, steady...)}
	client, err := newClient(cfg, dialer.DialContext)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	snapshot, err := client.Fetch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	assertHeartbeatTestWrites(t, dialer.connection(1), generatorPortModeRead, bmsMirrorsRead, statusBlockRead, powerBlockRead)
	if len(snapshot.Metrics) != 97 {
		t.Fatalf("metrics after replay = %d, want 97", len(snapshot.Metrics))
	}
	values := coherenceMetricValues(t, snapshot)
	for key, want := range map[string]float64{
		"LPP_B": 0, "LPP_C": 301, "CT_T_E": -5223,
		"DEYE_MODBUS_R500_RUN_STATE": 2,
		"Etdy_cg1":                   1, "Etdy_dcg1": 0, "t_cg_n1": 1299, "t_dcg_n1": 1293,
		"E_B_D": 4, "E_S_D": 6, "E_B_TO": 3602, "E_S_TO": 18625,
		"Etdy_use1": 4, "E_C_T": 3938, "PV_D_P_G": 9, "Etdy_ge1": 9,
		"R_T_D": 0, "GEN_P_D": 0, "GEN_P_TO": 0,
		"T_DC": 25, "AC_T": 23.4,
		"DEYE_MODBUS_R551_POWER_SWITCH_STATE": 1, "AC": 7,
		"DEYE_MODBUS_R553_WARNING_WORD_1_RAW": 0,
		"DEYE_MODBUS_R554_WARNING_WORD_2_RAW": 0,
		"DEYE_MODBUS_R555_FAULT_WORD_1_RAW":   0,
		"DEYE_MODBUS_R556_FAULT_WORD_2_RAW":   0,
		"DEYE_MODBUS_R557_FAULT_WORD_3_RAW":   0,
		"DEYE_MODBUS_R558_FAULT_WORD_4_RAW":   0,
		"B_T1":                                9, "B_V1": 615.8, "B_left_cap1": 100, "B_P1": -30, "B_C1": -0.05,
		"G_V_L1": 237.2, "G_V_L2": 230.3, "G_V_L3": 237.4,
	} {
		if got, ok := values[key]; !ok || got != want {
			t.Fatalf("captured %s = %v/%t, want %v", key, got, ok, want)
		}
	}
}

// Independent synthetic response with one word per offset from R500.
const statusBlockWireHex = "a5dd001015264b7856341202010000000000000000000000000103ca0000000100020003000400050006000700080009000a000b000c000d000e000f0010001100120013001400150016001700180019001a001b001c001d001e001f0020002100220023002400250026002700280029002a002b002c002d002e002f0030003100320033003400350036003700380039003a003b003c003d003e003f0040004100420043004400450046004700480049004a004b004c004d004e004f0050005100520053005400550056005700580059005a005b005c005d005e005f0060006100620063006484c35915"

func statusBlockWireFrame(t *testing.T) []byte {
	t.Helper()
	frame, err := hex.DecodeString(statusBlockWireHex)
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

func TestStatusBlockFragmentedFrameWithHeartbeat(t *testing.T) {
	frame := statusBlockWireFrame(t)
	if len(frame) != 234 {
		t.Fatalf("frame length = %d, want 234", len(frame))
	}
	stream := bytes.Join([][]byte{makeHeartbeatTestFrame(), frame}, nil)
	conn := &memoryConn{reader: &oneByteReader{reader: bytes.NewReader(stream)}}
	session := openHeartbeatTestSession(t, conn)
	session.next = slices.Index(fetchReadPlan(true, false), statusBlockRead)
	if session.next < 0 {
		t.Fatal("status block missing from plan")
	}
	values, err := session.readApproved(statusBlockRead)
	if err != nil {
		t.Fatal(err)
	}
	if len(values) != 101 {
		t.Fatalf("words = %d, want 101", len(values))
	}
	for i, v := range values {
		if v != uint16(i) {
			t.Fatalf("word %d = %d", i, v)
		}
	}
	assertHeartbeatTestWrites(t, conn, statusBlockRead)
}

func TestStatusBlockRejectsRetiredAndMismatchedFrames(t *testing.T) {
	// The old R500 x 6 request has the same starting register. R587 x 2
	// is a shorter subrange contained in the new block.
	for _, retired := range []struct{ request, reply string }{
		{"a517001045040078563412020000000000000000000000000000010301f4000685c6d015", "a51f001015045778563412020100000000000000000000000001030c00020000000000000000000098c82815"},
		{"a5170010450500785634120200000000000000000000000000000103024b0002b5a53415", "a517001015054e78563412020100000000000000000000000001030417fc00643e5cbf15"},
	} {
		request, err := hex.DecodeString(retired.request)
		if err != nil {
			t.Fatal(err)
		}
		reply, err := hex.DecodeString(retired.reply)
		if err != nil {
			t.Fatal(err)
		}
		for _, sequence := range []byte{request[5], 0x26} {
			request[5], reply[5] = sequence, sequence
			refreshOuterChecksum(request)
			refreshOuterChecksum(reply)
			if err := validateReadRequest(request, testLoggerSerial, modbusUnitID, statusBlockRead); err == nil {
				t.Fatal("accepted retired status register range")
			}
			if _, err := parseReadResponse(reply, testLoggerSerial, modbusUnitID, statusBlockRead); err == nil {
				t.Fatal("accepted retired short status response")
			}
		}
	}
	if _, err := parseReadResponse(powerBlockWireFrame(t), testLoggerSerial, modbusUnitID, statusBlockRead); err == nil {
		t.Fatal("accepted a power reply for the status block")
	}
	if _, err := parseReadResponse(statusBlockWireFrame(t), testLoggerSerial, modbusUnitID, powerBlockRead); err == nil {
		t.Fatal("accepted a status reply for the power block")
	}
}
