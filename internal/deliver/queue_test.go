package deliver

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"mailshow/internal/config"
	"mailshow/internal/store"
)

func TestMXRouting(t *testing.T) {
	const domain = "recipient.test"
	timeout := &net.DNSError{Err: "timeout", IsTimeout: true, IsTemporary: true}
	hosts, err := mxHosts(domain, nil, timeout)
	if len(hosts) != 0 || !errors.Is(err, timeout) || permanentDeliveryError(err) {
		t.Fatalf("temporary lookup failure: hosts=%v, err=%v", hosts, err)
	}
	hosts, err = mxHosts(domain, []*net.MX{{Pref: 0, Host: "."}}, nil)
	if len(hosts) != 0 || !permanentDeliveryError(err) {
		t.Fatalf("null MX: hosts=%v, err=%v", hosts, err)
	}
	for _, lookupErr := range []error{nil, &net.DNSError{IsNotFound: true}} {
		hosts, err = mxHosts(domain, nil, lookupErr)
		if err != nil || !slices.Equal(hosts, []string{domain}) {
			t.Fatalf("implicit MX: hosts=%v, err=%v", hosts, err)
		}
	}
	// LookupMX can return valid records alongside an error about a malformed entry.
	mxs := []*net.MX{{Pref: 10, Host: "mx1.test."}, {Pref: 20, Host: "mx2.test."}}
	hosts, err = mxHosts(domain, mxs, errors.New("malformed DNS record"))
	if err != nil || !slices.Equal(hosts, []string{"mx1.test", "mx2.test"}) {
		t.Fatalf("valid MX records: hosts=%v, err=%v", hosts, err)
	}
}

func TestDataAcceptedBeforePeerDisconnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := textproto.NewReader(bufio.NewReader(conn))
		fmt.Fprint(conn, "220 ready\r\n")
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			if line == "DATA" {
				fmt.Fprint(conn, "354 go\r\n")
				if _, err := reader.ReadDotBytes(); err == nil {
					fmt.Fprint(conn, "250 accepted\r\n")
				}
				return // Intentionally close before QUIT.
			}
			fmt.Fprint(conn, "250 ok\r\n")
		}
	}()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	service := New(&config.Config{Hostname: "mail.example.test"}, nil, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := service.dialAndSend(ctx, host, port, false, "from@a.test", "to@b.test", []byte("Subject: example\r\n\r\nbody\r\n")); err != nil {
		t.Fatal(err)
	}
}

func TestCancelActiveDeliveryPreservesRetryBudget(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path, err := s.WriteRaw([]byte("Subject: example\r\n\r\nbody\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, domain := range []string{"b.test", "c.test"} {
		for i := 0; i < 3; i++ {
			if err := s.Enqueue("from@a.test", fmt.Sprintf("to%d@%s", i, domain), path); err != nil {
				t.Fatal(err)
			}
		}
	}
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	service := New(&config.Config{Hostname: "mail.example.test", RelayHost: host, RelayPort: port}, s, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.PumpOnce(ctx)
	}()
	_ = ln.SetDeadline(time.Now().Add(5 * time.Second))
	for i := 0; i < 4; i++ {
		conn, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
	}
	items, err := s.ListQueue(10)
	if err != nil {
		t.Fatal(err)
	}
	active := make(map[string]int)
	for _, item := range items {
		if item.Status == "sending" {
			_, domain, _ := strings.Cut(item.RcptTo, "@")
			active[domain]++
		}
	}
	if active["b.test"] != 2 || active["c.test"] != 2 {
		t.Fatalf("active deliveries = %v", active)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("SMTP read did not stop on cancellation")
	}
	items, err = s.ListQueue(10)
	if err != nil || len(items) != 6 {
		t.Fatalf("queue = %v, err = %v", items, err)
	}
	for _, item := range items {
		if item.Status != "pending" || item.Attempts != 0 || item.LastError != "" || item.RawPath != path {
			t.Fatalf("cancelled delivery: %+v", item)
		}
	}
}
