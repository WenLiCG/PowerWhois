package api

import (
	"fmt"
	"github.com/gofiber/fiber/v2"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ServeWeb keeps a native installation on one loopback port without another web server.
func ServeWeb(app *fiber.App, root string) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	index := filepath.Join(root, "index.html")
	if info, e := os.Stat(index); e != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("web root must contain index.html")
	}
	app.Use(func(c *fiber.Ctx) error {
		if c.Path() == "/api" || strings.HasPrefix(c.Path(), "/api/") || c.Path() == "/app" || strings.HasPrefix(c.Path(), "/app/") {
			return c.SendStatus(404)
		}
		return c.Next()
	})
	bundle := regexp.MustCompile(`^/assets/[^/]+-[a-zA-Z0-9_-]{8,}\.[a-zA-Z0-9]+$`)
	app.Static("/", root, fiber.Static{ModifyResponse: func(c *fiber.Ctx) error {
		if c.Response().StatusCode() == fiber.StatusOK && bundle.MatchString(c.Path()) {
			c.Set("Cache-Control", "public, max-age=5184000, immutable")
		} else if c.Path() == "/" || strings.HasSuffix(c.Path(), ".html") {
			c.Set("Cache-Control", "no-cache")
		}
		return nil
	}})
	app.Get("/*", func(c *fiber.Ctx) error {
		if filepath.Ext(c.Path()) != "" {
			return c.SendStatus(404)
		}
		c.Set("Cache-Control", "no-cache")
		return c.SendFile(index)
	})
	return nil
}
