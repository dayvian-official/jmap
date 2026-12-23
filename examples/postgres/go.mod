// This example has its own module, so that the library does not get a database
// driver. It has no versions of its own. Run it from a clone of the repository.
// To copy it into a project of your own, remove the replace line at the end.
module github.com/dayvian-official/jmap/examples/postgres

go 1.27.5

require (
	github.com/dayvian-official/jmap v0.1.0
	github.com/jackc/pgx/v5 v5.13.0
)

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

replace github.com/dayvian-official/jmap => ../..
