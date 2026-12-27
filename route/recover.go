package route

import (
	"runtime/debug"

	"github.com/FChannel0/FChannel-Server/config"
	"github.com/gofiber/fiber/v2"
)

// RecoverPanic turns a panic inside the request chain into a 500 answer
// instead of a dead instance. FChannel indexes remote documents the way its
// legacy collections are shaped, so a peer serving an unexpected form (a bare
// Note where a thread collection was expected) unwound through fasthttp and
// killed the process, taking every board offline until the next manual start.
// The log line carries the stack, because the instance stays up to write it.
func RecoverPanic(c *fiber.Ctx) (err error) {
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}

		config.Log.Printf("PANIC %s %s: %v\n%s", c.Method(), c.OriginalURL(), recovered, debug.Stack())

		c.Response().Reset()
		err = c.Status(500).SendString("Internal Server Error")
	}()

	return c.Next()
}
