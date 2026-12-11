// Package redisfake stands in for Redis in unit tests whose code reaches the
// global client through models/redis/store: an in-process server that speaks
// RESP2 for PING, GET, SET (with NX or XX) and DEL, keeping strings in memory.
// Nothing expires: a test lives far less than any TTL it sets. It never ships.
package redisfake

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/redis/go-redis/v9"

	redisInit "github.com/akashc777/OneCamp/initializers/redis"
)

type server struct {
	mu   sync.Mutex
	data map[string]string
}

// Use starts a fake and points the global client at it until t ends.
func Use(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &server{data: map[string]string{}}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	prev := redisInit.RedisClient
	// RESP2 and no identity, so the client opens with no HELLO or CLIENT
	// SETINFO for the fake to answer.
	c := redis.NewClient(&redis.Options{Addr: ln.Addr().String(), Protocol: 2, DisableIdentity: true})
	redisInit.RedisClient = c
	t.Cleanup(func() {
		redisInit.RedisClient = prev
		_ = c.Close()
		_ = ln.Close()
	})
}

func (s *server) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		args, err := readCommand(r)
		if err != nil {
			return
		}
		if _, err := io.WriteString(conn, s.do(args)); err != nil {
			return
		}
	}
}

// readCommand reads one command: an array of bulk strings, as a client sends it.
func readCommand(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimRight(line, "\r\n"), "*"))
	if err != nil {
		return nil, fmt.Errorf("not a command: %q", line)
	}
	out := make([]string, 0, n)
	for range n {
		head, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		size, err := strconv.Atoi(strings.TrimPrefix(strings.TrimRight(head, "\r\n"), "$"))
		if err != nil || size < 0 {
			return nil, fmt.Errorf("not a bulk string: %q", head)
		}
		buf := make([]byte, size+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		out = append(out, string(buf[:size]))
	}
	return out, nil
}

const null = "$-1\r\n"

func (s *server) do(a []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(a) == 0 {
		return "-ERR empty command\r\n"
	}
	name := strings.ToUpper(a[0])
	switch {
	case name == "PING":
		return "+PONG\r\n"
	case name == "GET" && len(a) == 2:
		if v, ok := s.data[a[1]]; ok {
			return "$" + strconv.Itoa(len(v)) + "\r\n" + v + "\r\n"
		}
		return null
	case name == "SET" && len(a) >= 3:
		nx, xx := false, false
		for _, o := range a[3:] {
			switch strings.ToUpper(o) {
			case "NX":
				nx = true
			case "XX":
				xx = true
			}
		}
		_, exists := s.data[a[1]]
		if (nx && exists) || (xx && !exists) {
			return null
		}
		s.data[a[1]] = a[2]
		return "+OK\r\n"
	case name == "DEL" && len(a) >= 2:
		n := 0
		for _, k := range a[1:] {
			if _, ok := s.data[k]; ok {
				delete(s.data, k)
				n++
			}
		}
		return ":" + strconv.Itoa(n) + "\r\n"
	}
	return fmt.Sprintf("-ERR the fake doesn't answer %q\r\n", strings.Join(a, " "))
}
