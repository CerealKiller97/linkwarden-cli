package search

import (
	"github.com/CerealKiller97/linkwarden-go-sdk"
	"github.com/linkwarden/cli/cmd/commands/internal/tables"
	"github.com/linkwarden/cli/pkg/app"
)

func renderSearchResultsTable(app *app.App, links []linkwarden.Link) {
	tables.Links(app, "Search Results", links).Render()
}
