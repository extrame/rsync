.PHONY: all rsync clean test

all: rsync

rsync:
	go build -o rsync ./cmd/rsync

test:
	go test ./...

clean:
	rm -f rsync
	rm -f cmd/rsync/rsync

install: rsync
	install -m 755 rsync $(DESTDIR)$(bindir)/rsync
