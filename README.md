# tcp-proxy-go

simple tcp proxy with:
- support for multiple clients
- range-forwarding (for example one could forward everything between port 8000 and 8100)
- offset forwarding (port 8080 turns into 10080), this keeps local ports accessible

## usage
```sh
NAME:
   tcp-proxy - tunnel TCP connections over a single yamux session

USAGE:
   tcp-proxy [global options] [command [command options]]

COMMANDS:
   entry    accept the tunnel and forward streams to a local service
   exit     dial the tunnel and listen locally
   help, h  Shows a list of commands or help for one command

GLOBAL OPTIONS:
   --help, -h  show help
```

## example
**IMPORTANT:** This could expose services to other devices, this binary does not have any form of authentication
or encryption. as a workaround, you can use a SSH tunnel for example:

machine A:
```sh
tcp-proxy entry -tunnelip 127.0.0.1 -tunnelport 1111 -portstart 8000 -portend 9000
```

machine B:
```sh
ssh -N -f -L 127.0.0.1:1112:127.0.0.1:1111 user@machine-A
tcp-proxy exit -tunnelip 127.0.0.1 -tunnelport 1112 -offset 2000 -remotestart 8000 -remoteend 9000
```

simple example without ssh tunnel (services will be exposed):
forward a port range on machine A:
```sh
tcp-proxy entry -tunnelip 0.0.0.0 -tunnelport 1111 -portstart 8000 -portend 9000
```

connect with offset on machine B:
```sh
tcp-proxy exit -tunnelip <machine A's ip> -tunnelport 1111 -offset 2000 -remotestart 8000 -remoteend 9000
```
this would make every service running on machine A on ports 8000-9000 accessible on ports 10000-11000 on machine B (bound to localhost unless you pass `-listenip`)

## build
```sh
git clone https://github.com/tnrenzo/tcp-proxy-go.git
cd ./tcp-proxy-go
go build -o tcp-proxy .
```
