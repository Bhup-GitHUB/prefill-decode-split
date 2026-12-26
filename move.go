package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"
)

const cacheFile = "prompt.bin"

type steps struct {
	read, save, move, restore, first time.Duration
	bytes                            int64
}

func (s steps) total() time.Duration {
	return s.read + s.save + s.move + s.restore + s.first
}

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("run", flag.ExitOnError)
	var o options
	o.reader.name, o.writer.name = "reader", "writer"
	placeFlags(flags, &o)
	length := flags.Int("prompt-tokens", 4000, "prompt length")
	link := flags.Float64("link", 0, "link speed in Gb/s, 0 for no limit")
	flags.Parse(args)

	reader, writer := newClient(o.reader), newClient(o.writer)
	prompt, err := reader.prompt(ctx, *length)
	if err != nil {
		return err
	}
	s, err := readAndSave(ctx, reader, prompt)
	if err != nil {
		return err
	}
	if s, err = handOver(ctx, writer, o.dir, prompt, *link, s); err != nil {
		return err
	}

	fmt.Printf("read         %10.1f ms  %d tokens\n", ms(s.read), len(prompt))
	fmt.Printf("save         %10.1f ms\n", ms(s.save))
	fmt.Printf("move         %10.1f ms  %.1f MB\n", ms(s.move), float64(s.bytes)/1e6)
	fmt.Printf("restore      %10.1f ms\n", ms(s.restore))
	fmt.Printf("first token  %10.1f ms\n", ms(s.first))
	fmt.Printf("total        %10.1f ms\n", ms(s.total()))
	return nil
}

func readAndSave(ctx context.Context, reader client, prompt []int) (steps, error) {
	var s steps
	if _, err := reader.slot(ctx, "erase", ""); err != nil {
		return s, err
	}
	started := time.Now()
	if err := reader.read(ctx, 0, prompt); err != nil {
		return s, err
	}
	s.read = time.Since(started)

	started = time.Now()
	saved, err := reader.slot(ctx, "save", cacheFile)
	if err != nil {
		return s, err
	}
	s.save = time.Since(started)
	if saved != len(prompt) {
		return s, fmt.Errorf("the reader saved %d of %d tokens", saved, len(prompt))
	}
	return s, nil
}

func handOver(ctx context.Context, writer client, dir string, prompt []int, gbps float64, s steps) (steps, error) {
	if _, err := writer.slot(ctx, "erase", ""); err != nil {
		return s, err
	}
	target := filepath.Join(dir, "writer", cacheFile)
	defer os.Remove(target)

	var err error
	started := time.Now()
	if s.bytes, err = move(filepath.Join(dir, "reader", cacheFile), target, gbps); err != nil {
		return s, fmt.Errorf("cannot move the cache, check --dir matches pds up: %w", err)
	}
	s.move = time.Since(started)

	started = time.Now()
	if _, err := writer.slot(ctx, "restore", cacheFile); err != nil {
		return s, err
	}
	s.restore = time.Since(started)

	s.first, err = writer.firstTokenFromCache(ctx, prompt)
	return s, err
}

func move(from, to string, gbps float64) (int64, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer listener.Close()

	received := make(chan error, 1)
	go func() { received <- receive(listener, to) }()

	sent, err := sendFile(listener.Addr().String(), from, gbps)
	if err != nil {
		return 0, err
	}
	if err := <-received; err != nil {
		return 0, err
	}
	info, err := os.Stat(to)
	if err != nil {
		return 0, err
	}
	if info.Size() != sent {
		return 0, fmt.Errorf("sent %d bytes but %d arrived", sent, info.Size())
	}
	return sent, nil
}

func sendFile(addr, path string, gbps float64) (int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return 0, err
	}
	sent, err := copyLimited(conn, file, gbps)
	return sent, errors.Join(err, conn.Close())
}

func receive(listener net.Listener, path string) error {
	conn, err := listener.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, conn)
	return errors.Join(err, file.Close())
}

func copyLimited(to io.Writer, from io.Reader, gbps float64) (int64, error) {
	buf := make([]byte, 128<<10)
	started := time.Now()
	var sent int64
	for {
		n, err := from.Read(buf)
		if n > 0 {
			if _, err := to.Write(buf[:n]); err != nil {
				return sent, err
			}
			sent += int64(n)
			if gbps > 0 {
				due := time.Duration(float64(sent*8) / gbps)
				time.Sleep(due - time.Since(started))
			}
		}
		if err == io.EOF {
			return sent, nil
		}
		if err != nil {
			return sent, err
		}
	}
}

func ms(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}
