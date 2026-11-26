package archives

import (
	"github.com/CerealKiller97/linkwarden-go-sdk"
	"github.com/linkwarden/cli/cmd/commands/internal/tables"
	"github.com/linkwarden/cli/pkg/app"
)

func renderLinkTable(app *app.App, link linkwarden.Link) {
	tables.Links(app, "Links", []linkwarden.Link{link}).JSON(link).Render()
}
