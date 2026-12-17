package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDiscovery(t *testing.T) {
	msgs := discoveryMessages("homeassistant", "12345678", "Water meter", "flowIQ 2200", "wmbus-bridge/12345678/state", "wmbus-bridge/12345678/radio", "wmbus-bridge/12345678/availability")
	total, ok := msgs["homeassistant/sensor/wmbus_12345678/total/config"]
	if !ok {
		t.Fatalf("no total sensor; topics: %v", keys(msgs))
	}
	var c map[string]any
	if err := json.Unmarshal(total, &c); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{
		"device_class": "water", "state_class": "total_increasing", "unit_of_measurement": "m³",
		"unique_id": "wmbus_12345678_total", "value_template": "{{ value_json.total_m3 }}",
	} {
		if c[k] != want {
			t.Errorf("%s = %v, want %s", k, c[k], want)
		}
	}
	if _, ok := msgs["homeassistant/binary_sensor/wmbus_12345678/leak/config"]; !ok {
		t.Error("no leak binary sensor")
	}
	radio, ok := msgs["homeassistant/binary_sensor/wmbus_12345678/radio_problem/config"]
	if !ok || !strings.Contains(string(radio), `"state_topic":"wmbus-bridge/12345678/radio"`) {
		t.Errorf("radio problem sensor missing or on the wrong topic: %s", radio)
	}
	for topic, b := range msgs {
		if !json.Valid(b) || !strings.Contains(string(b), `"availability_topic"`) {
			t.Errorf("%s: bad config %s", topic, b)
		}
	}
}

func keys(m map[string][]byte) (k []string) {
	for x := range m {
		k = append(k, x)
	}
	return
}
