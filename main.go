package main

import (
	"context"
	"flag"
	"fmt"
	"math"
	"os"
	"os/signal"
	"syscall"
)

const usage = `usage: pds <command> [flags]

  up         start the reader and the writer
  run        send one request through both
  sweep      compare the split with the writer working alone
  stall      measure what a big prompt does to someone else's answer
  breakeven  tokens needed to pay back the move`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	commands := map[string]func(context.Context, []string) error{
		"up":        up,
		"run":       run,
		"sweep":     sweep,
		"stall":     stall,
		"breakeven": breakeven,
	}
	command, ok := commands[os.Args[1]]
	if !ok {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err := command(ctx, os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func breakeven(_ context.Context, args []string) error {
	flags := flag.NewFlagSet("breakeven", flag.ExitOnError)
	move := flags.Float64("move-ms", 86, "time to move the cache")
	slow := flags.Float64("slow-ms", 5, "time per token without the split")
	fast := flags.Float64("fast-ms", 0.5, "time per token on the writer")
	flags.Parse(args)

	if *fast >= *slow {
		return fmt.Errorf("the writer takes %g ms per token against %g ms, so the move never pays back", *fast, *slow)
	}
	fmt.Printf("%d tokens\n", breakEvenTokens(*move, *slow, *fast))
	return nil
}

func breakEvenTokens(moveMs, slowMs, fastMs float64) int {
	return int(math.Ceil(moveMs / (slowMs - fastMs)))
}

func cacheBytesPerToken(layers, kvHeads, headSize, bytesPerValue int) int {
	return 2 * layers * kvHeads * headSize * bytesPerValue
}
