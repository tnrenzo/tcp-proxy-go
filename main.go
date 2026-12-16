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
	"strings"
	"sync"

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

const (
	headersize = 2
	maxPort    = 65535
)

// parsePortRange parses an inclusive "START-END" port range (e.g. "8000-9000")
// and rejects values that would otherwise silently wrap when cast to uint16.
func parsePortRange(spec string) ([]uint16, error) {
	startStr, endStr, ok := strings.Cut(spec, "-")
	if !ok {
		return nil, fmt.Errorf("invalid port range %q, expected START-END", spec)
	}
	start, err := strconv.Atoi(strings.TrimSpace(startStr))
	if err != nil {
		return nil, fmt.Errorf("invalid start port in %q: %w", spec, err)
	}
	end, err := strconv.Atoi(strings.TrimSpace(endStr))
	if err != nil {
		return nil, fmt.Errorf("invalid end port in %q: %w", spec, err)
	}
	if start < 1 || start > maxPort || end < 1 || end > maxPort {
		return nil, fmt.Errorf("ports must be between 1 and %d, got %d-%d", maxPort, start, end)
	}
	if start > end {
		return nil, fmt.Errorf("start port %d is greater than end port %d", start, end)
	}
	ports := make([]uint16, 0, end-start+1)
	for p := start; p <= end; p++ {
		ports = append(ports, uint16(p))
	}
	return ports, nil
}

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

	// yamux streams have no half-close, so when either direction finishes we
	// must tear down both sides. Otherwise the remaining io.Copy blocks forever
	// on a peer that never closes and the connection leaks.
	var once sync.Once
	closeBoth := func() {
		once.Do(func() {
			a.Close()
			b.Close()
		})
	}
	defer closeBoth()

	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		r, err := io.Copy(b, a)
		// ignore close errors to prevent log spam
		if err != nil && !errors.Is(err, net.ErrClosed) {
			log.Println("[WARN]", err)
		}
		log.Printf("[INFO] %s->%s: %d bytes", a.RemoteAddr().String(), b.RemoteAddr().String(), r) // src->dst
		closeBoth()
	}()

	go func() {
		defer wg.Done()
		s, err := io.Copy(a, b)
		if err != nil && !errors.Is(err, net.ErrClosed) {
			log.Println("[WARN]", err)
		}
		log.Printf("[INFO] %s->%s: %d bytes", b.RemoteAddr().String(), a.RemoteAddr().String(), s)
		closeBoth()
	}()

	wg.Wait()
}

// runEntry: waits for exits to connect to the tunnel address and serves each one in its own goroutine.
// Only service.addr is used; the port to dial comes from each stream's header (service.port is ignored).
func runEntry(tunnel Tunnel, service Endpoint, remotePortsList []uint16) {
	if len(remotePortsList) == 0 {
		log.Println("[WARN] no remote ports configured, nothing to forward")
		return
	}
	log.Printf("[INFO] (entrynode) forwaring %d-%d\n", remotePortsList[0], remotePortsList[len(remotePortsList)-1])
	listener, err := net.Listen("tcp", tunnel.addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("[INFO] waiting for exit to connect on %s...\n", tunnel.addr)

	for {
		conn, err := listener.Accept()
		if err != nil {
			log.Println("[WARN]", err)
			continue
		}
		log.Printf("[INFO] %s connected to tunnel\n", conn.RemoteAddr().String())

		session, err := yamux.Server(conn, nil)
		if err != nil {
			log.Println("[WARN]", err)
			continue
		}

		go serveTunnel(session, service, remotePortsList)
	}
}

// serveTunnel: for every stream of one tunnel, reads the wanted port, checks it is inside the allowed range
// (first and last of remotePortsList) and, if so, dials it on service.addr and pipes the two together.
func serveTunnel(session *yamux.Session, service Endpoint, remotePortsList []uint16) {
	defer log.Printf("[INFO] tunnel from %s closed. waiting for new conn...\n", session.RemoteAddr().String())
	defer session.Close()
	if len(remotePortsList) == 0 {
		log.Println("[WARN] no remote ports configured, refusing tunnel")
		return
	}
	for {
		stream, err := session.Accept()
		if err != nil {
			log.Println("[WARN]", err)
			return // tunnel is dead atp
		}

		header, err := ReadHeader(stream)
		if err != nil {
			log.Println("[WARN]", err)
			stream.Close()
			continue
		}

		first, last := remotePortsList[0], remotePortsList[len(remotePortsList)-1]
		if header.Port < first || header.Port > last {
			log.Printf("[WARN] Tried requesting non forward port: %d\n", header.Port)
			stream.Close()
			continue
		}

		target, err := net.Dial("tcp", net.JoinHostPort(service.addr, strconv.Itoa(int(header.Port))))
		if err != nil {
			log.Println("[WARN]", err)
			stream.Close()
			continue
		}

		go pipe(stream, target)
	}
}

// runExit: dials the tunnel, then listens on one local port per remote port.
// listen.port is an offset: each remote port is reachable locally on remotePort + listen.port
// (remote 9005 with offset 2000 -> local 11005).
func runExit(tunnel Tunnel, listen Endpoint, remotePorts []uint16) {
	log.Printf("[INFO] (exitnode) ip %s offset %d.., remote ports %d-%d\n", listen.addr, listen.port, remotePorts[0], remotePorts[len(remotePorts)-1])
	tunnelConn, err := net.Dial("tcp", tunnel.addr)
	if err != nil {
		log.Fatal(err)
	}

	session, err := yamux.Client(tunnelConn, nil)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("[INFO] connected to tunnel at %s\n", tunnel.addr)

	for _, remotePort := range remotePorts {
		localPort := int(remotePort) + listen.port
		listener, err := net.Listen("tcp", net.JoinHostPort(listen.addr, strconv.Itoa(localPort)))
		if err != nil {
			log.Printf("[WARN] local port %d unavailable: %s", localPort, err)
			continue
		}
		go serveLocalPort(listener, session, remotePort)
	}
	select {} // block
}

// serveLocalPort: for every connection on one local port, open a stream and ask the entry for remotePort
func serveLocalPort(listener net.Listener, session *yamux.Session, remotePort uint16) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			log.Println("[WARN]", err)
			continue
		}
		stream, err := session.Open()
		if err != nil {
			log.Println("[WARN]", err)
			continue
		}

		if err := (StreamHeader{Port: remotePort}).Write(stream); err != nil {
			log.Println("[WARN]", err)
			conn.Close()
			continue
		}

		go pipe(conn, stream)
	}
}

func main() {
	cmd := &cli.Command{
		Name:  "tcp-proxy",
		Usage: "tunnel TCP connections over a single yamux session",
		Commands: []*cli.Command{
			{
				Name:  "entry",
				Usage: "accept the tunnel and forward streams to a local service",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "tunnel-bind-ip", Required: false, Value: "127.0.0.1", Usage: "ip the tunnel listens on"},
					&cli.IntFlag{Name: "tunnel-bind-port", Required: false, Value: 45000, Usage: "port the tunnel listens on"},
					&cli.StringFlag{Name: "forward-ports", Value: "25000-25999", Usage: "inclusive START-END range this entry offers to exits"},
					&cli.StringFlag{Name: "service-host", Value: "127.0.0.1", Usage: "host the forwarded ports are dialed on"},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					tun := newTunnel(c.String("tunnel-bind-ip"), c.Int("tunnel-bind-port"))
					if c.String("tunnel-bind-ip") != "127.0.0.1" {
						log.Printf("[WARN] tunnel ip is not on localhost, this could expose services to other devices\n")
					}

					remotePorts, err := parsePortRange(c.String("forward-ports"))
					if err != nil {
						return err
					}
					service := newEndpoint(c.String("service-host"), 0) // only the address is used; ports come from the stream headers
					runEntry(*tun, *service, remotePorts)
					return nil
				},
			},
			{
				Name:  "exit",
				Usage: "dial the tunnel and listen locally",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "tunnel-host", Required: false, Value: "127.0.0.1", Usage: "ip of the entry's tunnel"},
					&cli.IntFlag{Name: "tunnel-port", Required: false, Value: 45000, Usage: "port the tunnel listens on"},
					&cli.StringFlag{Name: "listen-ip", Value: "127.0.0.1", Usage: "ip to reach the ports on"},
					&cli.IntFlag{Name: "local-port-offset", Value: 28000, Usage: "number added to each remote port to get the local port (remote 9005 + 2000 = local 11005)"},
					&cli.StringFlag{Name: "remote-ports", Value: "25000-25999", Usage: "inclusive START-END range to request from the entry (must be inside the entry's forward-ports)"},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					tun := newTunnel(c.String("tunnel-host"), c.Int("tunnel-port"))
					if c.String("tunnel-host") != "127.0.0.1" {
						log.Printf("[WARN] tunnel ip is not on localhost, this could expose services to other devices\n")
					}

					remotePorts, err := parsePortRange(c.String("remote-ports"))
					if err != nil {
						return err
					}
					listen := newEndpoint(c.String("listen-ip"), int(c.Int("local-port-offset"))) // listen-ip + offset (the port field holds the offset)
					runExit(*tun, *listen, remotePorts)
					return nil
				},
			},
		},
	}

	if err := cmd.Run(context.Background(), os.Args); err != nil {
		log.Fatal(err)
	}
}
