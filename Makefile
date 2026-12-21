.PHONY: app build test bench lint run clean laptop-install laptop-on laptop-off

build:
	go build -o bin/sinkhole .

# The Mac app: bin/Sinkhole.app. Needs Xcode or its command line tools.
APP = bin/Sinkhole.app/Contents
app: build
	rm -rf bin/Sinkhole.app
	mkdir -p $(APP)/MacOS $(APP)/Resources
	cp macos/Info.plist $(APP)/
	cp macos/AppIcon.icns $(APP)/Resources/
	cp bin/sinkhole $(APP)/MacOS/sinkhole-helper
	swiftc -O -swift-version 5 -target $(shell uname -m)-apple-macos13.3 macos/main.swift -o $(APP)/MacOS/Sinkhole
	codesign --force --deep -s - bin/Sinkhole.app
	@echo "built bin/Sinkhole.app"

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
