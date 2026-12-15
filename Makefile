.PHONY: build test vet dist clean

build:
	go build -trimpath -ldflags="-s -w" -o dbping .

test:
	go test ./...

vet:
	go vet ./...

dist:
	bash build.sh

clean:
	rm -rf dist dbping dbping.exe
