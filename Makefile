.PHONY: test vet testdb example

test:
	go test ./...

vet:
	go vet ./...

testdb:
	createdb lux_go_test || true

# the example's database on the local Postgres, created unless it exists; the app seeds it
example:
	@psql -lqt | cut -d'|' -f1 | grep -qw lux_go_example || createdb lux_go_example
	cd example && LUX_ENV=$${LUX_ENV:-development} go run .
