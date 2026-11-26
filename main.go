package main

import (
	"errors"
	"io"
	"log"
	"net"
	"os"
	"strconv"

	"github.com/hashicorp/yamux"
)

type Tunnel struct {
	host string
}

type ServiceHost struct {
	host string
}

func newTunnel(address string, port int) *Tunnel {
	return &Tunnel{
		host: net.JoinHostPort(address, strconv.Itoa(port)),
	}
}

func newServiceHost(address string, port int) *ServiceHost {
	return &ServiceHost{
		host: net.JoinHostPort(address, strconv.Itoa(port)),
	}
}

func pipe(a, b net.Conn) {
	/* Copies bytes both ways between connections */
	defer a.Close()
	defer b.Close()

	go func() {
		r, err := io.Copy(b, a)
		// ignore close errors to prevent log spam
		if err != nil && !errors.Is(err, net.ErrClosed) {
			log.Println(err)
		}
		log.Printf("recv/send %d bytes", r)
	}()

	s, err := io.Copy(a, b)
	if err != nil && !errors.Is(err, net.ErrClosed) {
		log.Println(err)
	}
	log.Printf("recv/send %d bytes", s)

}

func service(tunnel Tunnel, host ServiceHost) {
	listener, err := net.Listen("tcp", tunnel.host)
	if err != nil {
		log.Fatal(err)
	}

	conn, err := listener.Accept()
	if err != nil {
		log.Fatal(err)
	}

	session, err := yamux.Server(conn, nil)
	if err != nil {
		log.Fatal(err)
	}

	for {
		stream, err := session.Accept()
		if err != nil {
			log.Fatal(err)
		}

		d, err := net.Dial("tcp", host.host)
		if err != nil {
			log.Println(err)
			continue
		}

		go pipe(stream, d)
	}
}

func local(tunnel Tunnel, host ServiceHost) {
	dial, err := net.Dial("tcp", tunnel.host)
	if err != nil {
		log.Fatal(err)
	}

	session, err := yamux.Client(dial, nil)
	if err != nil {
		log.Fatal(err)
	}

	listener, err := net.Listen("tcp", host.host)
	if err != nil {
		log.Fatal(err)
	}

	for {
		conn, err := listener.Accept()
		if err != nil {
			log.Println(err)
			continue
		}
		stream, err := session.Open()
		if err != nil {
			log.Println(err)
			continue
		}
		go pipe(conn, stream)
	}
}

func main() {
	argv := os.Args
	argc := len(argv)

	if argc == 1 {
		log.Fatal()
	}

	tun := newTunnel("127.0.0.1", 10000)
	m1 := newServiceHost("127.0.0.1", 8000)
	m2 := newServiceHost("127.0.0.1", 28000)

	switch argv[1] {
	case "service":
		service(*tun, *m1)
	case "local":
		local(*tun, *m2)
	default:
		log.Println("Unknown Command")
	}
}
