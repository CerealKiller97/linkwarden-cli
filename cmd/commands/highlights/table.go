package highlights

import (
	"github.com/CerealKiller97/linkwarden-go-sdk"
	"github.com/linkwarden/cli/cmd/commands/internal/tables"
	"github.com/linkwarden/cli/pkg/app"
)

func renderHighlightTable(app *app.App, highlight linkwarden.Highlight) {
	tables.Highlights(app, "Highlights", []linkwarden.Highlight{highlight}).JSON(highlight).Render()
}
