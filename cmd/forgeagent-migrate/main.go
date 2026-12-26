// Command forgeagent-migrate is the ant migration CLI for the ForgeAgent
// relational control-plane store. Set FORGEAGENT_DB_DRIVER=sqlite|postgres to
// select the dialect (default sqlite); FORGEAGENT_DB_DSN is the fallback DSN.
package main

import (
	"os"
	"strings"

	"github.com/skudra-go/ant/dialect/postgres"
	"github.com/skudra-go/ant/dialect/sqlite"
	"github.com/skudra-go/ant/migrate"

	"github.com/chenjpu/forgeagent/internal/database"
)

func main() {
	cfg := migrate.Config{
		Dir:        "internal/database/migrations",
		PerDialect: true,
		DSN:        os.Getenv("FORGEAGENT_DB_DSN"),
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("FORGEAGENT_DB_DRIVER")), "postgres") {
		migrate.Main[database.AppDB](postgres.Dialect, cfg)
		return
	}
	migrate.Main[database.AppDB](sqlite.Dialect, cfg)
}
