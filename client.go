package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const maxReread = 8

type client struct {
	name string
	url  string
}

type completion struct {
	Prompt      []int `json:"prompt"`
	Predict     int   `json:"n_predict"`
	Slot        int   `json:"id_slot"`
	CachePrompt bool  `json:"cache_prompt"`
	Temperature int   `json:"temperature"`
	Stream      bool  `json:"stream"`
	IgnoreEOS   bool  `json:"ignore_eos"`
}

type event struct {
	Stop    bool `json:"stop"`
	Timings struct {
		PromptTokens int `json:"prompt_n"`
	} `json:"timings"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func newClient(s server) client {
	return client{s.name, fmt.Sprintf("http://127.0.0.1:%d", s.port)}
}

func (c client) send(ctx context.Context, path string, body any) (*http.Response, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+path, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the %s did not answer, is pds up running? %w", c.name, err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return nil, fmt.Errorf("the %s refused %s: %s %s", c.name, path, resp.Status, text)
	}
	return resp, nil
}

func (c client) post(ctx context.Context, path string, body, out any) error {
	resp, err := c.send(ctx, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("cannot read the %s reply from %s: %w", path, c.name, err)
	}
	return nil
}

func (c client) slot(ctx context.Context, action, file string) (int, error) {
	var reply struct {
		Saved    int `json:"n_saved"`
		Restored int `json:"n_restored"`
	}
	err := c.post(ctx, "/slots/0?action="+action, map[string]string{"filename": file}, &reply)
	return reply.Saved + reply.Restored, err
}

func (c client) read(ctx context.Context, slot int, prompt []int) error {
	var reply event
	err := c.post(ctx, "/completion", completion{Prompt: prompt, Slot: slot, CachePrompt: true}, &reply)
	if err != nil {
		return err
	}
	if reply.Timings.PromptTokens != len(prompt) {
		return fmt.Errorf("the %s read %d of %d prompt tokens, its slot was not empty", c.name, reply.Timings.PromptTokens, len(prompt))
	}
	return nil
}

func (c client) write(ctx context.Context, prompt []int, tokens int, onToken func()) (int, error) {
	resp, err := c.send(ctx, "/completion", completion{
		Prompt: prompt, Predict: tokens, CachePrompt: true, Stream: true, IgnoreEOS: true,
	})
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	lines := bufio.NewScanner(resp.Body)
	lines.Buffer(nil, 4<<20)
	for lines.Scan() {
		data, ok := strings.CutPrefix(lines.Text(), "data: ")
		if !ok {
			continue
		}
		var e event
		if err := json.Unmarshal([]byte(data), &e); err != nil {
			return 0, fmt.Errorf("cannot read the stream from the %s: %w", c.name, err)
		}
		if e.Error != nil {
			return 0, fmt.Errorf("the %s failed while writing: %s", c.name, e.Error.Message)
		}
		if e.Stop {
			return e.Timings.PromptTokens, nil
		}
		onToken()
	}
	if err := lines.Err(); err != nil {
		return 0, err
	}
	return 0, fmt.Errorf("the %s closed the stream early, check its log", c.name)
}

func (c client) firstToken(ctx context.Context, prompt []int) (time.Duration, int, error) {
	started := time.Now()
	var first time.Duration
	read, err := c.write(ctx, prompt, 2, func() {
		if first == 0 {
			first = time.Since(started)
		}
	})
	if err == nil && first == 0 {
		err = fmt.Errorf("the %s wrote no tokens", c.name)
	}
	return first, read, err
}

func (c client) firstTokenFromCache(ctx context.Context, prompt []int) (time.Duration, error) {
	first, read, err := c.firstToken(ctx, prompt)
	if err != nil {
		return 0, err
	}
	if read > maxReread {
		return 0, fmt.Errorf("the handover did not work, the writer read %d of %d prompt tokens again; check that both servers use the same model, context and cache types", read, len(prompt))
	}
	return first, nil
}

func (c client) prompt(ctx context.Context, length int) ([]int, error) {
	if length < 1 {
		return nil, errors.New("the prompt needs at least one token")
	}
	var text strings.Builder
	for i := 0; i <= length/8; i++ {
		fmt.Fprintf(&text, "Order %d left warehouse %d on day %d and arrived late. ", i, i%17, i%365)
	}
	var reply struct {
		Tokens []int `json:"tokens"`
	}
	err := c.post(ctx, "/tokenize", map[string]any{"content": text.String(), "add_special": true}, &reply)
	if err != nil {
		return nil, err
	}
	if len(reply.Tokens) < length {
		return nil, fmt.Errorf("made only %d of %d prompt tokens", len(reply.Tokens), length)
	}
	return reply.Tokens[:length], nil
}
