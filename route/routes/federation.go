package routes

import (
	"os"

	"github.com/gofiber/fiber/v2"
)

func FederationDocument(ctx *fiber.Ctx) error {
	doc, err := os.ReadFile("FEDERATION.md")
	if err != nil {
		ctx.Status(fiber.StatusNotFound)
		ctx.Set("Content-Type", "text/plain; charset=utf-8")
		return ctx.SendString("FEDERATION.md not available")
	}

	ctx.Set("Content-Type", "text/markdown; charset=utf-8")
	return ctx.Send(doc)
}
