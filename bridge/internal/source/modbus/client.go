package modbus

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/RCooLeR/jinko-exporter/bridge/internal/config"
	"github.com/RCooLeR/jinko-exporter/bridge/internal/model"
	"github.com/RCooLeR/jinko-exporter/bridge/internal/source"
	"github.com/RCooLeR/jinko-exporter/bridge/internal/source/jinko"
	"github.com/rs/zerolog/log"
)

const (
	profileName        = "jks-6-20h-ei-readonly-v1"
	expectedDeviceType = uint16(0x0006)
)

var _ source.Source = (*Client)(nil)

// Client is deliberately a closed, read-only profile. It has no API for raw
// Modbus frames, arbitrary register addresses, or Modbus write functions.
type Client struct {
	cfg           config.ModbusConfig
	host          netip.Addr
	loggerSerial  uint32
	dial          dialContextFunc
	gate          chan struct{}
	capabilities  *profileCapabilities
	metadata      map[string]string
	energyDivisor energyDivisor
}

func New(cfg config.ModbusConfig) (*Client, error) {
	return newClient(cfg, defaultDialContext)
}

func newClient(cfg config.ModbusConfig, dial dialContextFunc) (*Client, error) {
	host, err := netip.ParseAddr(strings.TrimSpace(cfg.Host))
	if err != nil || !host.Is4() {
		return nil, fmt.Errorf("modbus host must be a literal IPv4 address")
	}
	if !host.IsPrivate() {
		return nil, fmt.Errorf("modbus host must be a private literal IPv4 address")
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return nil, fmt.Errorf("modbus port must be between 1 and 65535")
	}
	serial, err := strconv.ParseUint(strings.TrimSpace(cfg.LoggerSerial), 10, 32)
	if err != nil || serial == 0 {
		return nil, fmt.Errorf("modbus logger serial must be a non-zero decimal uint32")
	}
	if cfg.UnitID != uint(modbusUnitID) {
		return nil, fmt.Errorf("modbus unit ID must be 1 for the locked %s profile", profileName)
	}
	if cfg.Timeout <= 0 || cfg.Timeout > 30*time.Second {
		return nil, fmt.Errorf("modbus timeout must be greater than zero and at most 30s")
	}
	if dial == nil {
		return nil, fmt.Errorf("modbus dialer is required")
	}

	return &Client{
		cfg:          cfg,
		host:         host,
		loggerSerial: uint32(serial),
		dial:         dial,
		gate:         make(chan struct{}, 1),
	}, nil
}

func (c *Client) Name() string {
	return "modbus"
}

func (c *Client) Fetch(ctx context.Context) (*model.Snapshot, error) {
	if ctx == nil {
		return nil, fmt.Errorf("modbus fetch context is required")
	}
	select {
	case c.gate <- struct{}{}:
		defer func() { <-c.gate }()
	case <-ctx.Done():
		source.RecordModbusRequests(ctx, 0)
		return nil, ctx.Err()
	}

	operationCtx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	var evidence *model.ModbusEvidence
	if c.cfg.ValidationEvidenceEnabled {
		evidence = &model.ModbusEvidence{StartedAt: time.Now().UTC()}
	}
	includeProfileGates := c.capabilities == nil
	session, err := openReadSession(
		operationCtx,
		c.dial,
		c.host,
		c.cfg.Port,
		c.loggerSerial,
		modbusUnitID,
		includeProfileGates,
		c.cfg.MetadataEnabled,
	)
	if err != nil {
		source.RecordModbusRequests(ctx, 0)
		return nil, err
	}
	defer func() {
		source.RecordModbusRequests(ctx, session.requestsSent)
		_ = session.Close()
	}()

	// Cache both profile gates and any enabled metadata as one acquisition.
	// A failed or interrupted acquisition leaves no partially validated state.
	if includeProfileGates {
		capabilities, err := c.validateProfile(session)
		if err != nil {
			return nil, err
		}
		var metadata map[string]string
		if c.cfg.MetadataEnabled {
			metadata, err = readMetadata(session)
			if err != nil {
				return nil, fmt.Errorf("read raw firmware metadata: %w", err)
			}
		}
		// Commit the complete acquisition together. A failed metadata read must
		// not cache the preceding profile gates or a partial metadata vector.
		if err := operationCtx.Err(); err != nil {
			return nil, err
		}
		divisor, energyErr := energyDivisorForFirmware(metadata)
		c.capabilities = &capabilities
		c.metadata = metadata
		c.energyDivisor = divisor
		if energyErr != nil {
			log.Warn().Err(energyErr).Str("source", "modbus").
				Msg("omitting unvalidated energy telemetry; publishing other validated inverter measurements")
		}
	}

	// Register 133 is mutable operating configuration rather than an inherent
	// device capability, so it is re-read to gate generator metrics on every Fetch.
	generatorPortModeWords, err := session.readApproved(generatorPortModeRead)
	if err != nil {
		return nil, fmt.Errorf("read generator port mode: %w", err)
	}
	if evidence != nil {
		evidence.BMSWindow.StartedAt = time.Now().UTC()
	}
	bmsWords, err := session.readApproved(bmsMirrorsRead)
	if evidence != nil {
		evidence.BMSWindow.FinishedAt = time.Now().UTC()
	}
	if err != nil {
		return nil, fmt.Errorf("read BMS telemetry mirrors: %w", err)
	}
	bmsMetrics, err := decodeBMSMirrors(bmsWords)
	if err != nil {
		return nil, fmt.Errorf("decode BMS telemetry mirrors: %w", err)
	}

	// R500, R551-552 and R553-558 share one request and one observation
	// window. Preserve the diagnostic fields without inventing separate times.
	if evidence != nil {
		evidence.RelayWindow.StartedAt = time.Now().UTC()
	}
	status, err := session.readApproved(statusBlockRead)
	if evidence != nil {
		evidence.RelayWindow.FinishedAt = time.Now().UTC()
		evidence.AlertWindow = evidence.RelayWindow
		evidence.RunStateWindow = evidence.RelayWindow
	}
	if err != nil {
		return nil, fmt.Errorf("read status block 500-600: %w", err)
	}

	// Only previously validated fields are decoded. The parser checks
	// the exact register count before any offsets are used.
	const statusBase = statusBlockStart
	gridWords := status[598-statusBase : 601-statusBase]
	gridVoltages, err := decodeGridVoltages(gridWords)
	if err != nil {
		return nil, fmt.Errorf("decode grid phase voltages: %w", err)
	}

	inverterTemperatureWords := status[540-statusBase : 542-statusBase]
	inverterTemperatures, err := decodeInverterTemperatures(inverterTemperatureWords)
	if err != nil {
		return nil, fmt.Errorf("decode DC/AC temperatures: %w", err)
	}

	temperatureWords := status[586-statusBase : 587-statusBase]
	batteryTemperature, err := decodeBatteryTemperature(temperatureWords)
	if err != nil {
		return nil, fmt.Errorf("decode battery temperature: %w", err)
	}

	voltageSOCWords := status[587-statusBase : 589-statusBase]
	batteryVoltage, batterySOC, err := decodeBatteryVoltageSOC(voltageSOCWords)
	if err != nil {
		return nil, fmt.Errorf("decode battery voltage and SOC: %w", err)
	}

	flowWords := status[590-statusBase : 592-statusBase]
	batteryPower, batteryCurrent, err := decodeBatteryFlow(flowWords)
	if err != nil {
		return nil, fmt.Errorf("decode battery power and current: %w", err)
	}

	energyWords := status[514-statusBase : 530-statusBase]
	var energyMetrics []metricValue
	if c.energyDivisor != 0 {
		energyMetrics, err = decodeEnergyMetrics(energyWords, c.energyDivisor)
		if err != nil {
			return nil, fmt.Errorf("decode energy counters: %w", err)
		}
	}

	relayStatusWords := status[551-statusBase : 553-statusBase]
	powerSwitchState, acRelayStatus, err := decodePowerAndACRelayStatus(relayStatusWords)
	if err != nil {
		return nil, fmt.Errorf("decode power and AC relay status: %w", err)
	}

	warningFaultWords := status[553-statusBase : 559-statusBase]
	warningFaultValues, err := decodeWarningFaultWords(warningFaultWords)
	if err != nil {
		return nil, fmt.Errorf("decode warning/fault raw words: %w", err)
	}

	runStateWords := status[500-statusBase : 506-statusBase]
	runState, err := decodeRunState(runStateWords)
	if err != nil {
		return nil, fmt.Errorf("decode run-state block: %w", err)
	}

	generatorEnergyWords := status[536-statusBase : 540-statusBase]
	power, err := session.readApproved(powerBlockRead)
	if err != nil {
		return nil, fmt.Errorf("read power block 604-708: %w", err)
	}
	// The parser enforces exactly 105 registers. Keep all halves of a
	// measurement in this one FC03 response. Slice ends are exclusive.
	const powerBase = powerBlockStart
	generatorElectricalWords := power[661-powerBase : 672-powerBase]
	// Unsupported generator values must not discard independently validated
	// inverter measurements. Keep the entire generator group absent rather than
	// inventing nonzero values or retaining previously published zeros.
	generatorMetrics, generatorErr := decodeGeneratorZeroOnly(generatorPortModeWords, generatorEnergyWords, generatorElectricalWords)
	if generatorErr != nil && !errors.Is(generatorErr, errGeneratorDomainUnvalidated) {
		return nil, fmt.Errorf("decode generator telemetry: %w", generatorErr)
	}

	loadVoltageWords := power[640-powerBase : 647-powerBase]
	loadVoltages, err := decodeLoadVoltages(loadVoltageWords)
	if err != nil {
		return nil, fmt.Errorf("decode load phase voltages: %w", err)
	}
	upsPowers, err := decodeUPSPowers(loadVoltageWords, power[696-powerBase:700-powerBase])
	if err != nil {
		return nil, fmt.Errorf("decode UPS load powers: %w", err)
	}

	gridPowers, gridPowerErr := decodeGridPowers(power[622-powerBase:626-powerBase], power[687-powerBase:691-powerBase])
	if gridPowerErr != nil && !errors.Is(gridPowerErr, errPowerIncoherent) {
		return nil, fmt.Errorf("decode grid powers: %w", gridPowerErr)
	}

	outputWords := power[627-powerBase : 639-powerBase]
	loadLowWords := power[650-powerBase : 654-powerBase]
	loadFrequencyWords := power[655-powerBase : 660-powerBase]
	loadFrequency, err := decodeLoadFrequency(loadFrequencyWords)
	if err != nil {
		return nil, fmt.Errorf("decode load frequency: %w", err)
	}
	directLoadPowers, loadPowerErr := decodeDirectLoadPowers(loadLowWords, loadFrequencyWords)
	if loadPowerErr != nil && !errors.Is(loadPowerErr, errPowerIncoherent) {
		return nil, fmt.Errorf("decode direct-load powers: %w", loadPowerErr)
	}
	output, err := decodeOutputScalars(outputWords)
	if err != nil {
		return nil, fmt.Errorf("decode output scalars: %w", err)
	}
	outputPowers, outputPowerErr := decodeOutputActivePowers(outputWords, power[691-powerBase:696-powerBase])
	if outputPowerErr != nil && !errors.Is(outputPowerErr, errPowerIncoherent) {
		return nil, fmt.Errorf("decode output active powers: %w", outputPowerErr)
	}

	pv, err := decodePVInputs(power[672-powerBase:680-powerBase], c.capabilities.ratedPowerW)
	if err != nil {
		return nil, fmt.Errorf("decode PV inputs: %w", err)
	}

	gridFrequencyCurrentWords := power[609-powerBase : 620-powerBase]
	gridFrequencyCurrent, err := decodeGridFrequencyCurrents(gridFrequencyCurrentWords)
	if err != nil {
		return nil, fmt.Errorf("decode grid frequency and currents: %w", err)
	}
	externalCT, ctPowerErr := decodeExternalCT(gridFrequencyCurrentWords, power[705-powerBase:709-powerBase])
	if ctPowerErr != nil && !errors.Is(ctPowerErr, errPowerIncoherent) {
		return nil, fmt.Errorf("decode external-CT currents and powers: %w", ctPowerErr)
	}
	internalGridPowers, internalPowerErr := decodeInternalGridPowers(power[604-powerBase:608-powerBase], power[700-powerBase:704-powerBase])
	if internalPowerErr != nil && !errors.Is(internalPowerErr, errPowerIncoherent) {
		return nil, fmt.Errorf("decode internal-grid powers: %w", internalPowerErr)
	}

	metricValues := []metricValue{
		{key: "Pr1", value: c.capabilities.ratedPowerW},
		{key: "UPS_P", value: upsPowers[3]},
		{key: "C_P_L1", value: upsPowers[0]},
		{key: "C_P_L2", value: upsPowers[1]},
		{key: "C_P_L3", value: upsPowers[2]},
		{key: "C_V_L1", value: loadVoltages[0]},
		{key: "C_V_L2", value: loadVoltages[1]},
		{key: "C_V_L3", value: loadVoltages[2]},
		{key: "L_F", value: loadFrequency},
		{key: "E_Puse_t1", value: directLoadPowers.totalW},
		{key: "G_V_L1", value: gridVoltages[0]},
		{key: "G_V_L2", value: gridVoltages[1]},
		{key: "G_V_L3", value: gridVoltages[2]},
		{key: "PG_F1", value: gridFrequencyCurrent.frequencyHz},
		{key: "G_C_L1", value: gridFrequencyCurrent.currents[0]},
		{key: "G_C_L2", value: gridFrequencyCurrent.currents[1]},
		{key: "G_C_L3", value: gridFrequencyCurrent.currents[2]},
		{key: "AV1", value: output.voltages[0]},
		{key: "AV2", value: output.voltages[1]},
		{key: "AV3", value: output.voltages[2]},
		{key: "AC1", value: output.currents[0]},
		{key: "AC2", value: output.currents[1]},
		{key: "AC3", value: output.currents[2]},
		{key: "A_Fo1", value: output.frequencyHz},
		{key: "DP1", value: pv.powersW[0]},
		{key: "DP2", value: pv.powersW[1]},
		{key: "DV1", value: pv.voltagesV[0]},
		{key: "DC1", value: pv.currentsA[0]},
		{key: "DV2", value: pv.voltagesV[1]},
		{key: "DC2", value: pv.currentsA[1]},
		{key: "S_P_T", value: pv.totalPowerW},
		{key: "T_DC", value: inverterTemperatures[0]},
		{key: "AC_T", value: inverterTemperatures[1]},
		{key: "B_T1", value: batteryTemperature},
		{key: "B_V1", value: batteryVoltage},
		{key: "B_left_cap1", value: batterySOC},
		{key: "B_P1", value: batteryPower},
		{key: "B_C1", value: batteryCurrent},
		{key: "AC", value: float64(acRelayStatus)},
	}
	// Publish only complete, coherent power groups. Independent measurements
	// (including the direct-load total, CT currents and SOC) stay current.
	if loadPowerErr == nil {
		metricValues = append(metricValues,
			metricValue{key: "LPP_A", value: directLoadPowers.phasesW[0]},
			metricValue{key: "LPP_B", value: directLoadPowers.phasesW[1]},
			metricValue{key: "LPP_C", value: directLoadPowers.phasesW[2]},
		)
	}
	for _, group := range [...]struct {
		keys   [4]string
		values [4]float64
		err    error
	}{
		{[4]string{"G_P_L1", "G_P_L2", "G_P_L3", "PG_Pt1"}, gridPowers, gridPowerErr},
		{[4]string{"CT1_P_E", "CT2_P_E", "CT3_P_E", "CT_T_E"}, externalCT.powersW, ctPowerErr},
		{[4]string{"GS_A", "GS_B", "GS_C", "GS_T"}, internalGridPowers, internalPowerErr},
		{[4]string{"INV_O_P_L1", "INV_O_P_L2", "INV_O_P_L3", "INV_O_P_T"}, outputPowers, outputPowerErr},
	} {
		if group.err != nil {
			continue
		}
		for i, key := range group.keys {
			metricValues = append(metricValues, metricValue{key: key, value: group.values[i]})
		}
	}
	metricValues = append(metricValues, bmsMetrics...)
	metricValues = append(metricValues, energyMetrics...)
	metricValues = append(metricValues, generatorMetrics...)
	metrics := make([]model.Metric, 0, len(metricValues)+len(warningFaultValues)+len(externalCT.currentsA)+2)
	for _, item := range metricValues {
		metric, err := canonicalMetric(item.key, item.value)
		if err != nil {
			return nil, err
		}
		metrics = append(metrics, metric)
	}
	for index, value := range externalCT.currentsA {
		metrics = append(metrics, model.Metric{
			Group: "grid",
			Key:   fmt.Sprintf("JINKO_MODBUS_R%d_EXTERNAL_CT_L%d_CURRENT", 613+index, index+1),
			Name:  fmt.Sprintf("External CT Current L%d", index+1),
			Unit:  "A",
			Value: value,
		})
	}
	metrics = append(metrics, modbusWarningFaultMetrics(warningFaultValues)...)
	metrics = append(metrics, model.Metric{
		Group: "status",
		Key:   "DEYE_MODBUS_R551_POWER_SWITCH_STATE",
		Name:  "Deye Inverter Power Switch State",
		Unit:  "",
		Value: float64(powerSwitchState),
	})
	metrics = append(metrics, model.Metric{
		Group: "status",
		Key:   "DEYE_MODBUS_R500_RUN_STATE",
		Name:  "Deye Inverter Run State Code",
		Unit:  "",
		Value: float64(runState),
	})
	if err := session.complete(); err != nil {
		return nil, fmt.Errorf("complete fixed Modbus Fetch plan: %w", err)
	}

	meta := map[string]string{
		"profile":          profileName,
		"transport":        "solarman-v5-over-tcp",
		"modbus_function":  "03",
		"device_type_code": "0x0006",
		"rated_power_w":    strconv.FormatFloat(c.capabilities.ratedPowerW, 'f', 0, 64),
		"mppt_count":       strconv.FormatUint(uint64(c.capabilities.mpptCount), 10),
		"phase_count":      strconv.FormatUint(uint64(c.capabilities.phaseCount), 10),
	}
	for key, value := range c.metadata {
		meta[key] = value // fresh map: callers cannot mutate the cached metadata
	}
	collectedAt := time.Now().UTC()
	if evidence != nil {
		// Only retain successfully decoded words after the entire immutable
		// request plan has completed. No transport frames or identity escape.
		copy(evidence.BMSWords[:], bmsWords)
		copy(evidence.RelayWords[:], relayStatusWords)
		copy(evidence.AlertWords[:], warningFaultWords)
		evidence.RunState = runStateWords[0]
		evidence.FinishedAt = collectedAt
	}
	if err := operationCtx.Err(); err != nil {
		return nil, err
	}
	if generatorErr != nil {
		log.Warn().Err(generatorErr).Str("source", c.Name()).
			Msg("omitting unvalidated generator telemetry; publishing validated inverter measurements")
	}
	for _, powerErr := range []error{loadPowerErr, gridPowerErr, ctPowerErr, internalPowerErr, outputPowerErr} {
		if powerErr != nil {
			log.Warn().Err(powerErr).Str("source", c.Name()).
				Msg("omitting incoherent power group from this poll")
		}
	}
	return &model.Snapshot{
		Source:         c.Name(),
		DeviceSN:       strings.TrimSpace(c.cfg.DeviceSN),
		ParentSN:       strings.TrimSpace(c.cfg.LoggerSerial),
		CollectedAt:    collectedAt,
		Metrics:        metrics,
		Meta:           meta,
		ModbusEvidence: evidence,
	}, nil
}

func modbusWarningFaultMetrics(values [6]uint16) []model.Metric {
	definitions := [...]struct {
		key  string
		name string
	}{
		{key: "DEYE_MODBUS_R553_WARNING_WORD_1_RAW", name: "Deye Inverter Warning Word 1 (Raw U16)"},
		{key: "DEYE_MODBUS_R554_WARNING_WORD_2_RAW", name: "Deye Inverter Warning Word 2 (Raw U16)"},
		{key: "DEYE_MODBUS_R555_FAULT_WORD_1_RAW", name: "Deye Inverter Fault Word 1 (Raw U16)"},
		{key: "DEYE_MODBUS_R556_FAULT_WORD_2_RAW", name: "Deye Inverter Fault Word 2 (Raw U16)"},
		{key: "DEYE_MODBUS_R557_FAULT_WORD_3_RAW", name: "Deye Inverter Fault Word 3 (Raw U16)"},
		{key: "DEYE_MODBUS_R558_FAULT_WORD_4_RAW", name: "Deye Inverter Fault Word 4 (Raw U16)"},
	}
	metrics := make([]model.Metric, 0, len(definitions))
	for index, definition := range definitions {
		metrics = append(metrics, model.Metric{
			Group: "alert",
			Key:   definition.key,
			Name:  definition.name,
			Unit:  "",
			Value: float64(values[index]),
		})
	}
	return metrics
}

func (c *Client) validateProfile(session *readSession) (profileCapabilities, error) {
	values, err := session.readApproved(deviceTypeRead)
	if err != nil {
		return profileCapabilities{}, fmt.Errorf("validate Modbus device type: %w", err)
	}
	if len(values) != 1 || values[0] != expectedDeviceType {
		got := uint16(0)
		if len(values) == 1 {
			got = values[0]
		}
		return profileCapabilities{}, fmt.Errorf("refusing telemetry for device type 0x%04X; expected 0x%04X", got, expectedDeviceType)
	}

	values, err = session.readApproved(capabilityRead)
	if err != nil {
		return profileCapabilities{}, fmt.Errorf("validate Modbus capability profile: %w", err)
	}
	capabilities, err := decodeCapabilities(values)
	if err != nil {
		return profileCapabilities{}, fmt.Errorf("validate Modbus capability profile: %w", err)
	}
	return capabilities, nil
}

func canonicalMetric(key string, value float64) (model.Metric, error) {
	metric, ok := jinko.CanonicalizeMetric(model.Metric{Key: key, Value: value})
	if !ok {
		return model.Metric{}, fmt.Errorf("missing canonical metric definition for %s", key)
	}
	return metric, nil
}
