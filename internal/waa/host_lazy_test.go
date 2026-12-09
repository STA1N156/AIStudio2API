package waa

import (
	"context"
	"testing"
	"time"
)

func TestLazyPageInterfaces(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const script = `
var BotGuard = { a: function (_, ready) {
  function check(condition, label) {
    if (!condition) throw new Error(label);
  }
  function checkWindow(win) {
    const names = Object.getOwnPropertyNames(win);
    check(names.includes("URL") && names.indexOf("URL") === names.lastIndexOf("URL"), "URL enumeration");
    const descriptor = Object.getOwnPropertyDescriptor(win, "URL");
    check(typeof descriptor.value === "function" && descriptor.value === win.URL, "URL descriptor");
    check(new win.URL("/local", "https://example.invalid").pathname === "/local", "URL constructor");
    const image = win.document.createElement("img");
    check(image instanceof win.HTMLImageElement && image instanceof win.HTMLElement, "interface inheritance");
    check(Object.getOwnPropertyNames(win.HTMLImageElement.prototype).includes("src"), "prototype members");
  }
  checkWindow(globalThis);
  const frame = document.createElement("iframe");
  document.body.appendChild(frame);
  checkWindow(frame.contentWindow);
  ready(function (done) { done("ok"); }, function () {});
} };
`
	vm, err := NewRuntime(ctx, Options{
		Challenge:   Challenge{GlobalName: "BotGuard", Program: "local-test", InterpreterHash: "local-test"},
		Interpreter: script,
		Profile:     Profile{PageURL: "https://example.invalid/", Locale: "en-US", TimeZone: "UTC"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	if proof, err := vm.Proof(ctx, "local-test", "hello"); err != nil || proof != "ok" {
		t.Fatalf("local proof = %q, %v", proof, err)
	}
}
