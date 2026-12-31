package main

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strconv"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"froniusmqtt/internal/config"
	"froniusmqtt/internal/mqtttls"
)

const testTimeout = 8 * time.Second

func printJSON(v any) { json.NewEncoder(os.Stdout).Encode(v) }

// runCAImport: froniusmqtt ca-import <hochgeladene Datei> <Ziel> [Broker-Host]
func runCAImport(src, dest, host string) {
	info, err := mqtttls.Import(src, dest)
	if err != nil {
		code := "not_a_certificate"
		if errors.Is(err, mqtttls.ErrTooLarge) {
			code = "too_large"
		} else if !errors.Is(err, mqtttls.ErrNotACertificate) {
			code = "write_failed"
		}
		printJSON(map[string]any{"success": false, "code": code})
		return
	}
	sugg := ""
	if !info.IsCA {
		// Namen einer CA benennen die Ausstellerin, nicht den Broker.
		sugg = mqtttls.SuggestServername(host, info.Names)
	}
	printJSON(map[string]any{"success": true, "path": dest, "info": info, "suggested_servername": sugg})
}

// runCAInfo: froniusmqtt ca-info <Datei>
func runCAInfo(file string) {
	printJSON(map[string]any{"path": file, "info": mqtttls.Info(file)})
}

type testResult struct {
	OK        bool   `json:"ok"`
	Broker    string `json:"broker"`
	TLS       bool   `json:"tls"`
	Kind      string `json:"kind,omitempty"`
	Message   string `json:"message,omitempty"`
	Suggested string `json:"suggested_servername,omitempty"`
}

// runMQTTTest: froniusmqtt mqtt-test <config> - verbindet sich einmal mit den
// GESPEICHERTEN Einstellungen und trennt wieder (es wird nichts publiziert).
func runMQTTTest(cfgPath string) {
	mp, err := config.LoadMQTT(cfgPath)
	if err != nil {
		printJSON(testResult{Kind: mqtttls.KindOther, Message: err.Error()})
		return
	}
	m := *mp
	res := testResult{Broker: m.Broker(), TLS: m.TLS}
	if m.Host == "" {
		res.Kind, res.Message = mqtttls.KindOther, "kein Broker eingetragen"
		printJSON(res)
		return
	}
	fail := func(err error) {
		res.Kind, _ = mqtttls.Classify(err, m.TLS)
		res.Message = trim(err.Error(), 300)
		printJSON(res)
	}
	addr := net.JoinHostPort(m.Host, strconv.Itoa(m.Port))

	var tc *tls.Config
	if m.TLS {
		tc, err = mqtttls.Config(m.CAFile, m.Servername)
		if err != nil {
			res.Kind, res.Message = mqtttls.KindCAFile, err.Error()
			printJSON(res)
			return
		}
		// Erst ein reiner TLS-Handshake: liefert die Fehler typisiert
		// (paho gibt sie teils nur als Text weiter) und die Namen im
		// Zertifikat des Brokers fuer den Vorschlag.
		probe := tc.Clone()
		if probe.ServerName == "" {
			probe.ServerName = m.Host
		}
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: testTimeout}, "tcp", addr, probe)
		if err != nil {
			kind, names := mqtttls.Classify(err, true)
			res.Kind, res.Message = kind, trim(err.Error(), 300)
			if kind == mqtttls.KindName {
				res.Suggested = mqtttls.SuggestServername(m.Host, names)
			}
			printJSON(res)
			return
		}
		conn.Close()
	}

	b := make([]byte, 3)
	rand.Read(b)
	opts := mqtt.NewClientOptions().AddBroker(m.Broker()).
		SetClientID("froniusmqtt_test_" + hex.EncodeToString(b)).
		SetConnectTimeout(testTimeout).SetAutoReconnect(false).SetConnectRetry(false)
	if m.Username != "" {
		opts.SetUsername(m.Username).SetPassword(m.Password)
	}
	if tc != nil {
		opts.SetTLSConfig(tc)
	}
	c := mqtt.NewClient(opts)
	t := c.Connect()
	if !t.WaitTimeout(testTimeout + 2*time.Second) {
		fail(errors.New("timeout"))
		return
	}
	if err := t.Error(); err != nil {
		fail(err)
		return
	}
	c.Disconnect(100)
	res.OK = true
	printJSON(res)
}

func trim(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
