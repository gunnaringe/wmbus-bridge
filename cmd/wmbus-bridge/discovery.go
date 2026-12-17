package main

import (
	"encoding/json"
	"fmt"
)

// Home Assistant MQTT discovery: one device with one entity per value, all
// reading the same retained JSON state topic, sharing the availability topic.

type haDevice struct {
	Identifiers  []string `json:"identifiers"`
	Name         string   `json:"name"`
	Manufacturer string   `json:"manufacturer"`
	Model        string   `json:"model"`
	SerialNumber string   `json:"serial_number"`
	SWVersion    string   `json:"sw_version"`
}

type haEntity struct {
	component string // "sensor" or "binary_sensor"
	key       string
	cfg       map[string]any
	radio     bool // reads the radio topic, not the meter's state topic
}

func discoveryMessages(prefix, id, deviceName, model, stateTopic, radioTopic, availTopic string) map[string][]byte {
	dev := haDevice{
		Identifiers: []string{"wmbus_" + id}, Name: deviceName,
		Manufacturer: "Kamstrup", Model: model, SerialNumber: id, SWVersion: "wmbus-bridge " + version,
	}
	num := func(key, name, field, unit, class, stateClass, icon string, diag bool) haEntity {
		c := map[string]any{
			"name":           name,
			"value_template": fmt.Sprintf("{{ value_json.%s }}", field),
		}
		if unit != "" {
			c["unit_of_measurement"] = unit
		}
		if class != "" {
			c["device_class"] = class
		}
		if stateClass != "" {
			c["state_class"] = stateClass
		}
		if icon != "" {
			c["icon"] = icon
		}
		if diag {
			c["entity_category"] = "diagnostic"
		}
		return haEntity{component: "sensor", key: key, cfg: c}
	}
	flag := func(key, name, code, class string) haEntity {
		return haEntity{component: "binary_sensor", key: key, cfg: map[string]any{
			"name":           name,
			"device_class":   class,
			"value_template": fmt.Sprintf("{{ 'ON' if '%s' in value_json.status else 'OFF' }}", code),
		}}
	}
	entities := []haEntity{
		num("total", "Total", "total_m3", "m³", "water", "total_increasing", "", false),
		num("month_start", "Month start", "target_m3", "m³", "water", "", "", false),
		num("flow", "Flow", "flow_m3h", "m³/h", "volume_flow_rate", "measurement", "", false),
		num("max_flow", "Max flow last month", "max_flow_m3h", "m³/h", "volume_flow_rate", "", "", false),
		num("min_water_temperature", "Min water temperature", "min_flow_temperature_c", "°C", "temperature", "measurement", "", false),
		num("max_water_temperature", "Max water temperature", "max_flow_temperature_c", "°C", "temperature", "measurement", "", false),
		num("min_ambient_temperature", "Min ambient temperature", "min_external_temperature_c", "°C", "temperature", "measurement", "", false),
		num("last_seen", "Last telegram", "timestamp", "", "timestamp", "", "", true),
		num("rssi", "Signal", "rssi", "", "", "measurement", "mdi:signal", true),
		{component: "sensor", key: "status", cfg: map[string]any{"name": "Status", "value_template": "{{ value_json.status }}", "icon": "mdi:water-check", "entity_category": "diagnostic"}},
		flag("leak", "Leak", "LEAK", "moisture"),
		flag("burst", "Burst", "BURST", "problem"),
		flag("dry", "Dry", "DRY", "problem"),
		flag("reverse", "Reverse flow", "REVERSE", "problem"),
		// The radio's own health, so a dead stick or antenna shows up in
		// Home Assistant and not only as missing readings.
		{component: "binary_sensor", key: "radio_problem", radio: true, cfg: map[string]any{
			"name": "Radio problem", "device_class": "problem", "entity_category": "diagnostic",
			"value_template": "{{ 'OFF' if value_json.ok else 'ON' }}",
		}},
		{component: "sensor", key: "radio_level", radio: true, cfg: map[string]any{
			"name": "Radio noise level", "state_class": "measurement", "icon": "mdi:waveform", "entity_category": "diagnostic",
			"value_template": "{{ value_json.level }}",
		}},
		{component: "sensor", key: "radio_received", radio: true, cfg: map[string]any{
			"name": "Radio data received", "unit_of_measurement": "%", "state_class": "measurement", "icon": "mdi:download-network", "entity_category": "diagnostic",
			"value_template": "{{ value_json.received_pct }}",
		}},
	}
	out := map[string][]byte{}
	for _, e := range entities {
		uid := fmt.Sprintf("wmbus_%s_%s", id, e.key)
		e.cfg["unique_id"] = uid
		e.cfg["state_topic"] = stateTopic
		if e.radio {
			e.cfg["state_topic"] = radioTopic
		}
		e.cfg["availability_topic"] = availTopic
		e.cfg["device"] = dev
		b, _ := json.Marshal(e.cfg)
		out[fmt.Sprintf("%s/%s/wmbus_%s/%s/config", prefix, e.component, id, e.key)] = b
	}
	return out
}
