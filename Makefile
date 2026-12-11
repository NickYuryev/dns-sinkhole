.PHONY: build test bench lint run clean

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
