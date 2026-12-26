# prefill-decode-split

Runs one LLM request across two llama.cpp servers. The reader only reads the prompt. The writer only writes the answer. A small Go program moves the KV cache between them over TCP, at a link speed you choose, and times every step.

![One chip reads the prompt, another writes the answer](diagram.png)

## Run it

You need Go 1.22, `llama-server` and a GGUF model without sliding window attention.

```
go build -o pds .
./pds up --model model.gguf
./pds run --prompt-tokens 4000 --link 10
./pds sweep
```

Stop `pds up` before the stall test, which starts its own servers.

```
./pds stall --model model.gguf
./pds breakeven --move-ms 86 --slow-ms 5 --fast-ms 0.5
```

The reader puts all its layers on the GPU if there is one. If the writer reads more than 8 prompt tokens after the handover, the run fails.

## What a big prompt does to someone else's answer

One user is getting a long answer. After 50 tokens, another user sends a 16,000 token prompt.

| Setup | Median gap before | Median gap during | Worst gap | Time to read the prompt |
|---|---|---|---|---|
| One server | 45 ms | 23,586 ms | 42,482 ms | 222 s |
| Split | 83 ms | 113 ms | 162 ms | 437 s |

Both setups had the same two CPU cores. The split gives one to each job, so both jobs are slower, but the answer keeps moving. The test ends when the prompt has been read, so it does not include a handover.

This is one run per setup with llama.cpp's default batch size of 2048. The shared server pauses once per batch, so a smaller `-b` should shorten each pause. I have not measured that. Every gap is in [results/stall.csv](results/stall.csv).

```
./pds stall --model model.gguf --shared-threads 4 \
  --reader-threads 2 --reader-cpus 5 --writer-threads 2 --writer-cpus a
```

## Moving the cache or reading the prompt again

Time to the first token of the answer, median of 3 runs. The reader has 4 threads and the writer has 1, so most of the gap comes from the faster reader.

| Prompt | Writer reads it | Split, 10 Gb/s | Split, 1 Gb/s |
|---|---|---|---|
| 1,000 | 10.6 s | 4.5 s | 4.8 s |
| 4,000 | 63.0 s | 25.1 s | 26.0 s |
| 16,000 | 586.3 s | 224.7 s | 228.5 s |

At 0.1 Gb/s the split still wins. At 0.01 Gb/s it loses: 4,000 tokens take 129.6 s, against 61.3 s for the writer alone. Every run is in [results/sweep.csv](results/sweep.csv) and [results/slow-links.csv](results/slow-links.csv).

```
./pds up --model model.gguf --reader-threads 4 --writer-threads 1
./pds sweep
./pds sweep --prompt-tokens 1000,4000 --links 0.1,0.01 --out results/slow-links.csv
```

## Hardware

A cloud server with 4 vCPUs (2 cores of an Intel Xeon 8488C), 16 GB of memory and no GPU. llama.cpp b13368, Llama 3.2 1B Instruct Q4_K_M.

The writer here is a CPU, so this measures the cost of the handover and the stall, not the speed of a real SRAM chip.
