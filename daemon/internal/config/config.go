// Package config liest die einzige Config-Datei des Daemons (config.json).
// Gleiches Muster wie beim Schwester-Plugin EaseeMQTT: EINE Datei, von der
// Perl-Web-UI (api.cgi) geschrieben, vom Go-Daemon direkt gelesen.
package config

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
)

// BatteryControlConfig steuert den optionalen, experimentellen Zugriff auf
// den undokumentierten Fronius-Endpunkt POST /config/timeofuse (siehe
// internal/fronius/control.go) - standardmaessig deaktiviert.
type BatteryControlConfig struct {
	Enabled  bool   `json:"enabled"`
	User     string `json:"user"`
	Password string `json:"password"`
	// ConfigPath: "auto" (zuerst /api/config/timeofuse versuchen, bei 404
	// Fallback /config/timeofuse - siehe control.go), oder explizit
	// "/config" bzw. "/api/config" wenn Auto-Detect am Zielgeraet nicht
	// zuverlaessig funktioniert.
	ConfigPath string `json:"config_path"`

	// SocLimit: minimalen Ladezustand (BAT_M0_SOC_MIN) lesen/setzen -
	// unabhaengig von Enabled (hold/release), gleiche Zugangsdaten.
	SocLimit SocLimitConfig `json:"soc_limit"`
}

// SocLimitConfig - siehe internal/bridge/soc.go. 0 = Default.
type SocLimitConfig struct {
	Enabled              bool `json:"enabled"`
	Min                  int  `json:"min"`                    // erlaubter Bereich fuer cmd/soc_min, Default 5
	Max                  int  `json:"max"`                    // Default 80
	WriteIntervalMinutes int  `json:"write_interval_minutes"` // Mindestabstand Schreiben, Default 10
	ReadIntervalMinutes  int  `json:"read_interval_minutes"`  // Lesen, Default 10
}

type FroniusConfig struct {
	Host                string               `json:"host"`
	PollIntervalSeconds int                  `json:"poll_interval_seconds"`
	HTTPTimeoutSeconds  int                  `json:"http_timeout_seconds"`
	BatteryControl      BatteryControlConfig `json:"battery_control"`
}

type MQTTConfig struct {
	UseLocalBroker bool   `json:"use_local_broker"` // reine UI-Anzeige, vom Daemon ignoriert
	Host           string `json:"host"`
	Port           int    `json:"port"`
	Username       string `json:"username"`
	Password       string `json:"password"`
	TopicPrefix    string `json:"topic_prefix"`
	ClientID       string `json:"client_id"`

	// EnabledCategories ist eine Positivliste der Topic-Kategorien
	// ("inverter","storage","meter","site" - das jeweils erste Segment
	// eines von poller.go erzeugten Topics), die tatsaechlich publiziert
	// werden. Gleiche Nil/leer-Semantik wie bei EaseeMQTTs
	// EnabledObservations: nil (Schluessel fehlt) = keine Einschraenkung,
	// alles publizieren; eine vorhandene (ggf. leere) Liste ist eine echte
	// Positivliste.
	EnabledCategories []string `json:"enabled_categories"`

	// MQTT ueber TLS (gleiches Konzept wie MiraiBase/abfallio): CA-Datei
	// wird in der Web-UI hochgeladen (internal/mqtttls), Zertifikate werden
	// immer geprueft. Port ist bei TLS der TLS-Port (setzt api.cgi).
	TLS        bool   `json:"tls"`
	CAFile     string `json:"tls_ca_file"`
	Servername string `json:"tls_servername"`
}

// Broker liefert die paho-URL (tcp:// bzw. ssl://).
func (m MQTTConfig) Broker() string {
	scheme := "tcp"
	if m.TLS {
		scheme = "ssl"
	}
	return fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(m.Host, strconv.Itoa(m.Port)))
}

// LoadMQTT liest nur den MQTT-Teil (fuer "froniusmqtt mqtt-test": soll auch
// funktionieren, bevor ein Wechselrichter eingetragen ist).
func LoadMQTT(path string) (*MQTTConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config.json konnte nicht gelesen werden (%s): %w", path, err)
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("config.json ist kein gueltiges JSON (%s): %w", path, err)
	}
	if plain, ok := Decrypt(path, c.MQTT.Password); ok {
		c.MQTT.Password = plain
	}
	c.MQTT.applyDefaults()
	return &c.MQTT, nil
}

func (m *MQTTConfig) applyDefaults() {
	if m.Port <= 0 || m.Port > 65535 {
		if m.TLS {
			m.Port = 8883
		} else {
			m.Port = 1883
		}
	}
	if m.TopicPrefix == "" {
		m.TopicPrefix = "fronius/"
	}
	if m.ClientID == "" {
		m.ClientID = "froniusmqtt"
	}
}

type Config struct {
	Fronius FroniusConfig `json:"fronius"`
	MQTT    MQTTConfig    `json:"mqtt"`
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config.json konnte nicht gelesen werden (%s): %w", path, err)
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("config.json ist kein gueltiges JSON (%s): %w", path, err)
	}

	// Passwoerter liegen in config.json verschluesselt vor (siehe crypto.go).
	// Faellt Decrypt() auf einen Wert zurueck, der kein gueltiges Chiffrat
	// ist, wird er unveraendert als Klartext behandelt (Uebergang von vor
	// Einfuehrung der Verschluesselung bereits bestehenden Dateien).
	if plain, ok := Decrypt(path, c.MQTT.Password); ok {
		c.MQTT.Password = plain
	}
	if plain, ok := Decrypt(path, c.Fronius.BatteryControl.Password); ok {
		c.Fronius.BatteryControl.Password = plain
	}

	if c.Fronius.Host == "" {
		return nil, fmt.Errorf("config.json: fronius.host ist leer - bitte in der Web-UI konfigurieren")
	}
	if c.Fronius.PollIntervalSeconds <= 0 {
		c.Fronius.PollIntervalSeconds = 5
	}
	if c.Fronius.HTTPTimeoutSeconds <= 0 {
		c.Fronius.HTTPTimeoutSeconds = 5
	}
	if c.Fronius.BatteryControl.ConfigPath == "" {
		c.Fronius.BatteryControl.ConfigPath = "auto"
	}
	sl := &c.Fronius.BatteryControl.SocLimit
	if sl.Min <= 0 {
		sl.Min = 5
	}
	if sl.Max <= 0 || sl.Max > 100 {
		sl.Max = 80
	}
	if sl.Min > sl.Max {
		return nil, fmt.Errorf("config.json: battery_control.soc_limit: min (%d) > max (%d)", sl.Min, sl.Max)
	}
	if sl.WriteIntervalMinutes <= 0 {
		sl.WriteIntervalMinutes = 10
	}
	if sl.ReadIntervalMinutes <= 0 {
		sl.ReadIntervalMinutes = 10
	}
	if c.MQTT.Host == "" {
		return nil, fmt.Errorf("config.json: mqtt.host ist leer - lokalen Broker aktivieren oder externen Broker eintragen")
	}
	c.MQTT.applyDefaults()
	return &c, nil
}
