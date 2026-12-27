package route

import (
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
)

func TestRecoverPanicAnswers500WithoutDying(t *testing.T) {
	app := fiber.New()

	app.Use(RecoverPanic)
	app.Get("/boom", func(*fiber.Ctx) error { panic("handler fell over") })

	resp, err := app.Test(httptest.NewRequest("GET", "/boom", nil))
	if err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode != 500 {
		t.Fatalf("a panicking handler must answer 500, got %d", resp.StatusCode)
	}

	ok, err := app.Test(httptest.NewRequest("GET", "/ok", nil))
	if err != nil {
		t.Fatal(err)
	}

	if ok.StatusCode != 404 {
		t.Fatalf("the app must keep serving after a panic, got %d", ok.StatusCode)
	}
}
