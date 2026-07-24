分别进行以下测试确保程序正确性

- gorsync(client, sender) -> cgo bridge -> rsync lib(server, receiver)
- gorsync(client, receiver) -> cgo bridge -> rsync lib(server, sender)
- gorsync(client, sender) -> os.Exec original rsync (server, receiver)
- gorsync(client, receiver) -> os.Exec original rsync (server, sender)
- rsync lib (client, sender) -> cgo bridge -> gorsync server(server, receiver)
- rsync lib (client, receiver) -> cgo bridge -> gorsync server(server, sender)
- os.Exec original rsync (client, sender) -> cgo bridge -> gorsync server(server, receiver)
- os.Exec original rsync (client, receiver) -> cgo bridge -> gorsync server(server, sender)
- gorsync(client, sender) -> remote ssh -> server(server, receiver)
- gorsync(client, receiver) -> remote ssh -> server(server, sender)

注意根据 rsync lib 和 rsync命令在client/server/sender/receiver的工作逻辑，并进行总结，指导gosync的实现。
