package modbus

const (
	statusBlockStart = 500
	statusBlockSize  = 600 - statusBlockStart + 1
	powerBlockStart  = 604
	powerBlockSize   = 708 - powerBlockStart + 1

	modbusUnitID         = byte(1)
	readHoldingRegisters = byte(0x03)
)

type readSpec struct {
	name     string
	sequence byte
	start    uint16
	quantity uint16
}

type readID byte

const (
	// Retired read IDs remain unused so old plans cannot select new blocks.
	deviceTypeRead         readID = 1
	capabilityRead         readID = 4
	generatorPortModeRead  readID = 20
	protocolVersionRead    readID = 28
	controllerVersionsRead readID = 29
	firmwareWordsRead      readID = 30
	batteryInputCodeRead   readID = 31
	bmsMirrorsRead         readID = 32
	powerBlockRead         readID = 33
	statusBlockRead        readID = 34
)

// approvedReadSpec is the immutable compile-time allowlist. Every range is
// compile-time reviewed against the evidence recorded in the validation
// document; each decoder states its narrower correlation and accepted-domain
// contract. There is deliberately no generic register entry point.
func approvedReadSpec(id readID) (readSpec, bool) {
	switch id {
	// Raw metadata validated on the 12 kW target in Stage 31. The explicit
	// metadata option can disable these cached reads; there are no cloud aliases.
	case protocolVersionRead:
		return readSpec{name: "protocol-version-raw", sequence: 0x1F, start: 2, quantity: 1}, true
	case controllerVersionsRead:
		return readSpec{name: "controller-version-bytes", sequence: 0x20, start: 11, quantity: 1}, true
	case firmwareWordsRead:
		return readSpec{name: "firmware-raw-words", sequence: 0x21, start: 14, quantity: 5}, true
	case batteryInputCodeRead:
		return readSpec{name: "battery-input-raw-code", sequence: 0x22, start: 24, quantity: 1}, true
	case deviceTypeRead:
		return readSpec{name: "device-type", sequence: 0x01, start: 0x0000, quantity: 1}, true
	case statusBlockRead:
		return readSpec{name: "status-block", sequence: 0x26, start: statusBlockStart, quantity: statusBlockSize}, true
	case powerBlockRead:
		return readSpec{name: "power-block", sequence: 0x25, start: powerBlockStart, quantity: powerBlockSize}, true
	case capabilityRead:
		return readSpec{name: "rated-power-mppt-phases", sequence: 0x09, start: 0x0014, quantity: 3}, true
	case bmsMirrorsRead:
		// Explicit FC03-only exception for the map's R/W BMS mirror bank.
		// Only the nonzero-correlated subset is decoded; no writes are possible.
		return readSpec{name: "bms-telemetry-mirrors", sequence: 0x23, start: 210, quantity: 9}, true
	case generatorPortModeRead:
		return readSpec{name: "generator-port-mode", sequence: 0x16, start: 0x0085, quantity: 1}, true
	default:
		return readSpec{}, false
	}
}
