module gitee.com/extrame/rsync

go 1.26.2

require (
	github.com/spf13/cobra v1.8.0
	github.com/spf13/pflag v1.0.5
)

require (
	gitee.com/extrame/rsync/lib/ssh v0.0.0-00010101000000-000000000000 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	golang.org/x/crypto v0.54.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
)

replace gitee.com/extrame/rsync/lib/ssh => ./lib/ssh
