package main

import (
	"context"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func sweep(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("sweep", flag.ExitOnError)
	var o options
	o.reader.name, o.writer.name = "reader", "writer"
	placeFlags(flags, &o)
	lengthList := flags.String("prompt-tokens", "1000,4000,16000", "prompt lengths")
	linkList := flags.String("links", "1,10,0", "link speeds in Gb/s, 0 for no limit")
	runs := flags.Int("runs", 3, "runs per case after one warmup")
	out := flags.String("out", "results/sweep.csv", "where to write every run")
	flags.Parse(args)

	lengths, err := numbers(*lengthList)
	if err != nil {
		return err
	}
	links, err := numbers(*linkList)
	if err != nil {
		return err
	}
	if *runs < 1 {
		return errors.New("--runs must be at least 1")
	}

	reader, writer := newClient(o.reader), newClient(o.writer)
	rows := [][]string{{"prompt_tokens", "path", "link_gbps", "run", "read_ms", "save_ms", "move_ms", "restore_ms", "first_token_ms", "total_ms"}}
	table := []string{tableHead(links), "|" + strings.Repeat("---|", len(links)+2)}
	for _, length := range lengths {
		prompt, err := reader.prompt(ctx, int(length))
		if err != nil {
			return err
		}
		alone := []float64{}
		split := make([][]float64, len(links))
		for i := 0; i <= *runs; i++ {
			fmt.Fprintf(os.Stderr, "%d tokens, run %d of %d\n", len(prompt), i, *runs)
			first, err := readAlone(ctx, writer, prompt)
			if err != nil {
				return err
			}
			read, err := readAndSave(ctx, reader, prompt)
			if err != nil {
				return err
			}
			if i > 0 {
				alone = append(alone, ms(first))
				rows = append(rows, row(len(prompt), "writer alone", "", i, steps{first: first}))
			}
			for j, link := range links {
				s, err := handOver(ctx, writer, o.dir, prompt, link, read)
				if err != nil {
					return err
				}
				if i > 0 {
					split[j] = append(split[j], ms(s.total()))
					rows = append(rows, row(len(prompt), "split", fmt.Sprint(link), i, s))
				}
			}
		}
		line := fmt.Sprintf("| %d | %s |", len(prompt), seconds(median(alone)))
		for _, times := range split {
			line += " " + seconds(median(times)) + " |"
		}
		table = append(table, line)
	}
	if err := writeCSV(*out, rows); err != nil {
		return err
	}
	fmt.Println(strings.Join(table, "\n"))
	return nil
}

func readAlone(ctx context.Context, writer client, prompt []int) (time.Duration, error) {
	if _, err := writer.slot(ctx, "erase", ""); err != nil {
		return 0, err
	}
	first, read, err := writer.firstToken(ctx, prompt)
	if err == nil && read != len(prompt) {
		err = fmt.Errorf("the writer alone read %d of %d tokens, its slot was not empty", read, len(prompt))
	}
	return first, err
}

func tableHead(links []float64) string {
	head := "| Prompt tokens | Writer alone |"
	for _, link := range links {
		if link == 0 {
			head += " Split, no limit |"
			continue
		}
		head += fmt.Sprintf(" Split, %g Gb/s |", link)
	}
	return head
}

func row(tokens int, path, link string, run int, s steps) []string {
	cells := []string{strconv.Itoa(tokens), path, link, strconv.Itoa(run)}
	for _, d := range []time.Duration{s.read, s.save, s.move, s.restore, s.first, s.total()} {
		cells = append(cells, fmt.Sprintf("%.1f", ms(d)))
	}
	return cells
}

func numbers(list string) ([]float64, error) {
	var values []float64
	for _, text := range strings.Split(list, ",") {
		value, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		if err != nil || value < 0 {
			return nil, fmt.Errorf("%q is not a valid number in %q", text, list)
		}
		values = append(values, value)
	}
	return values, nil
}

func median(values []float64) float64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}
	return (sorted[middle-1] + sorted[middle]) / 2
}

func seconds(ms float64) string {
	return fmt.Sprintf("%.1f s", ms/1000)
}

func writeCSV(path string, rows [][]string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("cannot create the results folder: %w", err)
	}
	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("cannot create the results file: %w", err)
	}
	return errors.Join(csv.NewWriter(file).WriteAll(rows), file.Close())
}
