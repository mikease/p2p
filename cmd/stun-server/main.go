package main

import (
	"flag"
	"log"
	"net"
	"os"

	"virtual-lan/transport/stun"
)

func main() {
	listen := flag.String("listen", ":3478", "UDP listen address")
	flag.Parse()
	logger := log.New(os.Stdout, "stun: ", log.LstdFlags|log.Lmicroseconds)
	conn, err := net.ListenUDP("udp", mustResolve(*listen))
	if err != nil {
		logger.Fatal(err)
	}
	defer conn.Close()
	logger.Printf("listening on %s", conn.LocalAddr())
	buf := make([]byte, 1500)
	for {
		n, remote, err := conn.ReadFromUDP(buf)
		if err != nil {
			logger.Printf("read: %v", err)
			continue
		}
		observed, ok := stun.AddrPortFromUDP(remote)
		if !ok {
			continue
		}
		resp, err := stun.BindingResponse(buf[:n], observed)
		if err != nil {
			continue
		}
		if _, err := conn.WriteToUDP(resp, remote); err != nil {
			logger.Printf("write to %s: %v", remote, err)
		}
	}
}

func mustResolve(addr string) *net.UDPAddr {
	resolved, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		log.Fatal(err)
	}
	return resolved
}
