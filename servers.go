package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

type server struct {
	name    string
	port    int
	layers  int
	threads int
	mask    string
	slots   int
}

type options struct {
	bin     string
	model   string
	context int
	dir     string
	reader  server
	writer  server
}

func serverFlags(flags *flag.FlagSet) *options {
	o := &options{reader: server{name: "reader", slots: 1}, writer: server{name: "writer", slots: 1}}
	flags.StringVar(&o.bin, "server", "llama-server", "path to llama-server")
	flags.StringVar(&o.model, "model", "", "path to a GGUF model")
	flags.IntVar(&o.context, "ctx", 20000, "context size per slot")
	flags.IntVar(&o.reader.layers, "reader-layers", 99, "reader layers on the GPU")
	flags.IntVar(&o.writer.layers, "writer-layers", 0, "writer layers on the GPU")
	flags.IntVar(&o.reader.threads, "reader-threads", 0, "reader CPU threads, 0 lets llama.cpp choose")
	flags.IntVar(&o.writer.threads, "writer-threads", 0, "writer CPU threads, 0 lets llama.cpp choose")
	flags.StringVar(&o.reader.mask, "reader-cpus", "", "reader CPU mask in hex")
	flags.StringVar(&o.writer.mask, "writer-cpus", "", "writer CPU mask in hex")
	placeFlags(flags, o)
	return o
}

func placeFlags(flags *flag.FlagSet, o *options) {
	flags.IntVar(&o.reader.port, "reader-port", 9001, "reader port")
	flags.IntVar(&o.writer.port, "writer-port", 9002, "writer port")
	flags.StringVar(&o.dir, "dir", "run", "folder for cache files and server logs")
}

func up(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("up", flag.ExitOnError)
	o := serverFlags(flags)
	flags.Parse(args)

	stop, err := startAll(ctx, o, o.reader, o.writer)
	if err != nil {
		return err
	}
	defer stop()
	fmt.Printf("reader on %d, writer on %d, ctrl-c to stop\n", o.reader.port, o.writer.port)
	<-ctx.Done()
	return nil
}

func startAll(ctx context.Context, o *options, servers ...server) (func(), error) {
	if o.model == "" {
		return nil, errors.New("no model given, pass --model with the path to a GGUF file")
	}
	if _, err := os.Stat(o.model); err != nil {
		return nil, fmt.Errorf("cannot open the model, check --model: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	var exits []chan error
	stop := func() {
		cancel()
		for _, exit := range exits {
			<-exit
		}
	}
	for _, s := range servers {
		exit, err := start(ctx, o, s)
		if err != nil {
			stop()
			return nil, err
		}
		exits = append(exits, exit)
	}
	for i, s := range servers {
		if err := waitHealthy(ctx, s, exits[i]); err != nil {
			stop()
			return nil, fmt.Errorf("%w, see %s", err, logPath(o, s))
		}
	}
	return stop, nil
}

func start(ctx context.Context, o *options, s server) (chan error, error) {
	if err := portFree(s.port); err != nil {
		return nil, fmt.Errorf("port %d for the %s is taken, is another pds running? %w", s.port, s.name, err)
	}
	slotDir := filepath.Join(o.dir, s.name)
	if err := os.MkdirAll(slotDir, 0o755); err != nil {
		return nil, fmt.Errorf("cannot create the cache folder: %w", err)
	}
	log, err := os.Create(logPath(o, s))
	if err != nil {
		return nil, fmt.Errorf("cannot create the server log: %w", err)
	}

	cmd := exec.CommandContext(ctx, o.bin, serverArgs(o, s, slotDir)...)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		log.Close()
		return nil, fmt.Errorf("cannot start the %s, check --server: %w", s.name, err)
	}

	exit := make(chan error, 1)
	go func() {
		exit <- cmd.Wait()
		close(exit)
		log.Close()
	}()
	return exit, nil
}

func serverArgs(o *options, s server, slotDir string) []string {
	args := []string{
		"-m", o.model,
		"-c", strconv.Itoa(o.context * s.slots),
		"-np", strconv.Itoa(s.slots),
		"-ngl", strconv.Itoa(s.layers),
		"-fa", "on",
		"-ctk", "f16",
		"-ctv", "f16",
		"--cache-ram", "0",
		"--host", "127.0.0.1",
		"--port", strconv.Itoa(s.port),
		"--slot-save-path", slotDir,
	}
	if s.threads > 0 {
		args = append(args, "-t", strconv.Itoa(s.threads))
	}
	if s.mask != "" {
		args = append(args, "--cpu-mask", s.mask)
	}
	return args
}

func logPath(o *options, s server) string {
	return filepath.Join(o.dir, s.name+".log")
}

func portFree(port int) error {
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	return l.Close()
}

func waitHealthy(ctx context.Context, s server, exit chan error) error {
	deadline := time.After(3 * time.Minute)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-exit:
			return fmt.Errorf("the %s stopped while loading (%v)", s.name, err)
		case <-deadline:
			return fmt.Errorf("the %s was not ready after 3 minutes", s.name)
		case <-tick.C:
			if healthy(s.port) {
				return nil
			}
		}
	}
}

func healthy(port int) bool {
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}
