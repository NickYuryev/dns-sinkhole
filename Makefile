.PHONY: build test bench lint run clean laptop-install laptop-on laptop-off

build:
	go build -o bin/sinkhole .

test:
	go test -v -race -count=1 ./...

bench:
	go test -bench=. -benchmem ./...

lint:
	go vet ./...

run: build
	./bin/sinkhole --verbose

clean:
	rm -rf bin/

# Laptop mode: install once (asks for your password), then switch on and off freely.
laptop-install: build
	sudo scripts/laptop.sh install

laptop-on:
	scripts/laptop.sh on

laptop-off:
	scripts/laptop.sh off
