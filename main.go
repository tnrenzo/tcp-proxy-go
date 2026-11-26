package main

import (
	"errors"
	"io"
	"log"
	"net"
	"os"
	"strconv"
)

func server(addr string, port int, targetaddr string, targetport int) {
	local := net.JoinHostPort(addr, strconv.Itoa(port))
	ln, err := net.Listen("tcp", local)
	if err != nil {
		log.Fatal(err)
	}
	defer ln.Close()

	for {
		conn, err := ln.Accept()
		if err != nil {
			log.Fatal(err)
		}

		go func() {
			handle(conn, targetaddr, targetport)
		}()
	}
}

func handle(conn net.Conn, targetaddr string, targetport int) {
	defer conn.Close()

	forward := net.JoinHostPort(targetaddr, strconv.Itoa(targetport))
	d, err := net.Dial("tcp", forward)
	if err != nil {
		log.Println(err)
		return
	}
	defer d.Close()

	go func() {
		read, err := io.Copy(d, conn)
		// ignore close errors to prevent log spam
		if err != nil && !errors.Is(err, net.ErrClosed) {
			log.Println(err)
			return
		}
		log.Printf("got %d bytes", read)
		d.Close()
	}()

	out_written, err := io.Copy(conn, d)

	// ignore close errors to prevent log spam
	if err != nil && !errors.Is(err, net.ErrClosed) {
		log.Println(err)
	}
	log.Printf("send %d bytes", out_written)
}

func main() {
	argv := os.Args
	argc := len(argv)

	if argc == 1 {
		log.Fatal()
	}

	switch argv[1] {
	case "m1":
		server("127.0.0.1", 7000, "127.0.0.1", 8000)
	case "m2":
		server("127.0.0.1", 28000, "127.0.0.1", 7000)
	default:
		log.Println("Unknown Command")
	}
}
