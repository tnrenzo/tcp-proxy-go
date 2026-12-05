package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"

	"github.com/hashicorp/yamux"
	"github.com/urfave/cli/v3"
)

type Tunnel struct {
	addr string
}

type Endpoint struct {
	addr string
	port int
}

const headersize = 2
type StreamHeader struct {
	Port uint16
}

func newTunnel(address string, port int) *Tunnel {
	return &Tunnel{
		addr: net.JoinHostPort(address, strconv.Itoa(port)),
	}
}

func newEndpoint(address string, port int) *Endpoint {
	return &Endpoint{
		addr: address,
		port: port,
	}
}

func (h StreamHeader) Write(w io.Writer) error {
	var buf [headersize]byte
	binary.BigEndian.PutUint16(buf[:], h.Port)
	_, err := w.Write(buf[:])
	return err
}

func ReadHeader(r io.Reader) (StreamHeader, error) {
	var buf [headersize]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		return StreamHeader{}, err
	}
	return StreamHeader{Port: binary.BigEndian.Uint16(buf[:])}, nil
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

func runEntry(tunnel Tunnel, host Endpoint) {
	listener, err := net.Listen("tcp", tunnel.addr)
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

		_, err = ReadHeader(stream)
		if err != nil {
			log.Println(err)
			stream.Close()
			continue
		}

		d, err := net.Dial("tcp", net.JoinHostPort(host.addr, strconv.Itoa(host.port)))
		if err != nil {
			log.Println(err)
			stream.Close()
			continue
		}

		go pipe(stream, d)
	}
}

func runExit(tunnel Tunnel, host Endpoint, remotePort uint16) {
	fmt.Printf("(local) started on %s:%d, target %d\n", host.addr, host.port, remotePort)
	dial, err := net.Dial("tcp", tunnel.addr)
	if err != nil {
		log.Fatal(err)
	}

	session, err := yamux.Client(dial, nil)
	if err != nil {
		log.Fatal(err)
	}

	listener, err := net.Listen("tcp", net.JoinHostPort(host.addr, strconv.Itoa(host.port)))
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

		if err := (StreamHeader{Port: remotePort}).Write(stream); err != nil {
			log.Println(err)
			conn.Close()
			continue
		}

		go pipe(conn, stream)
	}
}

func main() {
	tun := newTunnel("127.0.0.1", 10000)

	cmd := &cli.Command{
		Name:  "tcp-proxy",
		Usage: "tunnel TCP connections over a single yamux session",
		Commands: []*cli.Command{
			{
				Name:  "entry",
				Usage: "accept the tunnel and forward streams to a local service",
				Flags: []cli.Flag{
					&cli.IntFlag{Name: "forward", Value: 8000, Usage: "what port to forward into the tunnel"},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					service := newEndpoint("127.0.0.1", int(c.Int("forward"))) // what gets tunneled
					runEntry(*tun, *service)
					return nil
				},
			},
			{
				Name:  "exit",
				Usage: "dial the tunnel and listen locally",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "targetip", Required: true, Usage: "upstream host"},
					&cli.IntFlag{Name: "targetport", Value: 28000, Usage: "upstream port"},
					&cli.IntFlag{Name: "remoteport", Value: 8000, Usage: "forward port on the remote machine"},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					gateway := newEndpoint(c.String("targetip"), int(c.Int("targetport"))) // where you connect to
					runExit(*tun, *gateway, uint16(c.Int("remoteport")))
					return nil
				},
			},
		},
	}

	if err := cmd.Run(context.Background(), os.Args); err != nil {
		log.Fatal(err)
	}
}
