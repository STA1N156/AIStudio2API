package camoufoxnative

import "testing"

func TestBrowserStartupAndCachePreferences(t *testing.T) {
	prefs, err := firefoxPreferences("", "")
	if err != nil {
		t.Fatal(err)
	}
	if prefs["browser.startup.page"] != 0 || prefs["browser.startup.homepage"] != "about:blank" {
		t.Fatal("browser should start on an empty page")
	}
	if _, forced := prefs["browser.cache.memory.enable"]; forced {
		t.Fatal("leave the memory cache alone when there is no account disk cache")
	}
	directory := t.TempDir()
	cache := cachePreferences(directory)
	if cache["browser.cache.disk.parent_directory"] != directory || cache["browser.cache.memory.enable"] != false {
		t.Fatal("with an account disk cache, avoid duplicating it in memory")
	}
}
