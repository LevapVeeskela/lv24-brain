package server

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// applyConsoleEnvironment reads the web console switches (S5 §4).
func applyConsoleEnvironment(cfg *Config, getenv func(string) string) error {
	switch value := strings.ToLower(strings.TrimSpace(getenv("BRAIN_CONSOLE"))); value {
	case "", "on", "true", "1":
		cfg.ConsoleDisabled = false
	case "off", "false", "0":
		cfg.ConsoleDisabled = true
	default:
		return fmt.Errorf("server: BRAIN_CONSOLE must be on or off, got %q", value)
	}
	insecure, err := envBool(getenv, "BRAIN_CONSOLE_INSECURE_COOKIES", cfg.ConsoleInsecureCookies)
	if err != nil {
		return err
	}
	cfg.ConsoleInsecureCookies = insecure
	return nil
}

// validateConsoleCookies allows insecure console cookies only on an explicit
// loopback stand: BRAIN_PUBLIC_URL must be set, use http and name localhost,
// 127.0.0.0/8 or [::1]. BRAIN_ADDR is not consulted: inside a container it is
// 0.0.0.0 by design, and a published port would still reach the LAN, so only
// the browser-facing URL the operator declares tells a loopback stand apart.
func validateConsoleCookies(insecure bool, publicURL string) error {
	if !insecure {
		return nil
	}
	if strings.TrimSpace(publicURL) == "" {
		return errors.New("server: BRAIN_CONSOLE_INSECURE_COOKIES=1 needs BRAIN_PUBLIC_URL set to a loopback http URL (http://localhost:<port>, http://127.0.0.1:<port> or http://[::1]:<port>)")
	}
	parsed, err := url.Parse(publicURL)
	if err != nil {
		return errors.New("server: BRAIN_CONSOLE_INSECURE_COOKIES needs a valid BRAIN_PUBLIC_URL")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http":
	case "https":
		return errors.New("server: BRAIN_CONSOLE_INSECURE_COOKIES=1 is refused with an https BRAIN_PUBLIC_URL; secure cookies work there, unset it")
	default:
		return errors.New("server: BRAIN_CONSOLE_INSECURE_COOKIES=1 needs an http BRAIN_PUBLIC_URL on a loopback host")
	}
	if !loopbackHost(parsed.Hostname()) {
		return errors.New("server: BRAIN_CONSOLE_INSECURE_COOKIES=1 is allowed only for a loopback BRAIN_PUBLIC_URL (localhost, 127.0.0.0/8, [::1])")
	}
	return nil
}

// loopbackHost accepts exactly localhost and loopback addresses.
func loopbackHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
