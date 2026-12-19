package config

import "testing"

func TestReaderRequiresExplicitSources(t *testing.T) {
	env := validEnvironment()
	c, err := parseEnvironment(env)
	if err != nil || len(c.Reader.Sources) != 0 {
		t.Fatal("reader enabled by default")
	}
	env["TELEGRAM_READER_SOURCES"] = "*"
	c, err = parseEnvironment(env)
	if err != nil || !c.Reader.Sources.Allows("channel:111") || c.Reader.Sources.Allows("user:1") || c.Reader.Browser != "msedge" {
		t.Fatal("unexpected browser or source access")
	}
	env["TELEGRAM_READER_SOURCES"] = "channel:111, chat:222"
	c, err = parseEnvironment(env)
	if err != nil || len(c.Reader.Sources) != 2 || !c.Reader.Sources["channel:111"] || !c.Reader.Sources["chat:222"] {
		t.Fatal("wrong sources")
	}
	for _, bad := range []string{"user:1", "@name", "*,channel:1", "chat:0", "channel:12,", " "} {
		env["TELEGRAM_READER_SOURCES"] = bad
		if _, err := parseEnvironment(env); err != ErrInvalid {
			t.Fatal("accepted", bad)
		}
	}
}

func TestReaderBrowser(t *testing.T) {
	env := validEnvironment()
	env["TELEGRAM_READER_SOURCES"] = "channel:44,chat:23"
	for _, browser := range []string{"chrome", "msedge", "chromium"} {
		env["TELEGRAM_WEB_BROWSER"] = browser
		cfg, err := parseEnvironment(env)
		if err != nil || cfg.Reader.Browser != browser || !cfg.Reader.Sources.Allows("chat:23") {
			t.Fatal("invalid browser configuration", err)
		}
	}
	env["TELEGRAM_WEB_BROWSER"] = "custom.exe"
	if _, err := parseEnvironment(env); err != ErrInvalid {
		t.Fatal("accepted arbitrary executable")
	}
}
