.PHONY: test vet testdb

test:
	go test ./...

vet:
	go vet ./...

testdb:
	createdb lux_go_test || true
