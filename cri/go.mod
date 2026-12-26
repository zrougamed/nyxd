module github.com/zrougamed/nyxd/cri

go 1.27.5

require (
	github.com/zrougamed/nyxd v0.0.0
	google.golang.org/grpc v1.86.0
	k8s.io/cri-api v0.38.0
)

require (
	github.com/creack/pty v1.1.24 // indirect
	github.com/miekg/dns v1.1.74 // indirect
	golang.org/x/net v0.64.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261202194610-22e8acf14972 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/zrougamed/nyxd => ../
