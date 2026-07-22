.PHONY: all gosync clean test

all: gosync

gosync:
	cd gosync && go build -o gosync ./cmd/gosync

test:
	cd gosync && go test ./...

clean:
	rm -f gosync/gosync
	rm -f gosync/cmd/gosync/gosync

install: gosync
	install -m 755 gosync/gosync $(DESTDIR)$(bindir)/gosync
