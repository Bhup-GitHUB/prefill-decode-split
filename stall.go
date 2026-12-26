package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strconv"
	"time"
)

const tokensBefore = 50

type gaps struct {
	before, during []float64
}

func stall(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("stall", flag.ExitOnError)
	o := serverFlags(flags)
	length := flags.Int("prompt-tokens", 16000, "length of the big prompt")
	sharedThreads := flags.Int("shared-threads", 0, "CPU threads for the shared server, 0 lets llama.cpp choose")
	out := flags.String("out", "results/stall.csv", "where to write every gap")
	flags.Parse(args)

	both := server{name: "shared", port: o.reader.port, layers: o.reader.layers, threads: *sharedThreads, slots: 2}
	shared, err := measureStall(ctx, o, *length, both, both, 1)
	if err != nil {
		return err
	}
	split, err := measureStall(ctx, o, *length, o.writer, o.reader, 0)
	if err != nil {
		return err
	}

	rows := [][]string{{"setup", "phase", "gap_ms"}}
	rows = append(rows, gapRows("shared", shared)...)
	rows = append(rows, gapRows("split", split)...)
	if err := writeCSV(*out, rows); err != nil {
		return err
	}
	fmt.Println("| Setup | Median gap before | Median gap during | Worst gap |")
	fmt.Println("|---|---|---|---|")
	fmt.Println(gapLine("One server", shared))
	fmt.Println(gapLine("Split", split))
	return nil
}

func measureStall(ctx context.Context, o *options, length int, answering, reading server, readSlot int) (gaps, error) {
	var g gaps
	servers := []server{answering}
	if reading.port != answering.port {
		servers = append(servers, reading)
	}
	stop, err := startAll(ctx, o, servers...)
	if err != nil {
		return g, err
	}
	defer stop()

	writer, reader := newClient(answering), newClient(reading)
	big, err := reader.prompt(ctx, length)
	if err != nil {
		return g, err
	}
	small, err := writer.prompt(ctx, 32)
	if err != nil {
		return g, err
	}

	answer, finish := context.WithCancel(ctx)
	defer finish()
	var sent time.Time
	var last time.Time
	var readErr error
	count := 0
	readDone := make(chan struct{})
	_, err = writer.write(answer, small, -1, func() {
		now := time.Now()
		if count > 0 {
			gap := ms(now.Sub(last))
			if sent.IsZero() {
				g.before = append(g.before, gap)
			} else {
				g.during = append(g.during, gap)
			}
		}
		last = now
		count++
		if count == tokensBefore {
			sent = now
			go func() {
				readErr = reader.read(ctx, readSlot, big)
				close(readDone)
			}()
		}
		select {
		case <-readDone:
			finish()
		default:
		}
	})
	if ctx.Err() != nil {
		return g, ctx.Err()
	}
	select {
	case <-readDone:
	default:
		return g, errors.Join(errors.New("the answer ended before the big prompt was read, raise --ctx"), err)
	}
	if readErr != nil {
		return g, readErr
	}
	if len(g.during) == 0 {
		return g, errors.New("no tokens arrived while the big prompt was being read")
	}
	return g, nil
}

func gapRows(setup string, g gaps) [][]string {
	var rows [][]string
	for _, gap := range g.before {
		rows = append(rows, []string{setup, "before", strconv.FormatFloat(gap, 'f', 1, 64)})
	}
	for _, gap := range g.during {
		rows = append(rows, []string{setup, "during", strconv.FormatFloat(gap, 'f', 1, 64)})
	}
	return rows
}

func gapLine(setup string, g gaps) string {
	return fmt.Sprintf("| %s | %.0f ms | %.0f ms | %.0f ms |", setup, median(g.before), median(g.during), slices.Max(g.during))
}
