package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/JensvandeWiel/rig/internal/core"
)

const (
	// _startTimeout covers a daemon that first has to stop its processes.
	_startTimeout = 30 * time.Second
	// _respawn is how long a started daemon gets before another is started.
	_respawn = time.Second
	_poll    = 20 * time.Millisecond
)

// errDown means that no daemon answers on the socket.
var errDown = errors.New("the daemon is not running")

// ClientOptions configures a [Client].
type ClientOptions struct {
	// Dir is the state directory.
	Dir string
	// Spawn starts a daemon in the background.
	Spawn func(ctx context.Context) error
	// Notify tells the user something.
	Notify func(message string)
	// Logs reads the logs while no daemon writes them.
	Logs LogReader
	// Protocol is [Protocol] when zero.
	Protocol int
}

// Client talks to the daemon.
type Client struct {
	opts ClientOptions
	http *http.Client
}

// NewClient returns a client. It connects when asked for something.
func NewClient(opts ClientOptions) *Client {
	if opts.Protocol == 0 {
		opts.Protocol = Protocol
	}
	if opts.Notify == nil {
		opts.Notify = func(string) {}
	}
	transport := &http.Transport{
		// A connection for each request leaves nothing to close.
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			path, err := socketPath(opts.Dir)
			if err != nil {
				return nil, err
			}
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", path)
		},
	}
	return &Client{opts: opts, http: &http.Client{Transport: transport}}
}

// Processes lists what runs for an instance, or for all when it is empty. It
// does not start a daemon: without one nothing runs.
func (c *Client) Processes(ctx context.Context, instance string) ([]core.ProcessStatus, error) {
	var out []core.ProcessStatus
	err := c.send(ctx, http.MethodGet, _pathProcesses+"?"+url.Values{"instance": {instance}}.Encode(), nil, &out)
	if errors.Is(err, errDown) {
		return nil, nil
	}
	return out, err
}

// Logs returns the lines of an instance after a sequence number. It does not
// start a daemon.
func (c *Client) Logs(ctx context.Context, instance string, processes []string, after uint64) ([]core.LogEntry, error) {
	query := url.Values{"instance": {instance}, "after": {strconv.FormatUint(after, 10)}}
	query["process"] = processes
	var out []core.LogEntry
	err := c.send(ctx, http.MethodGet, _pathLogs+"?"+query.Encode(), nil, &out)
	if errors.Is(err, errDown) {
		entries, readErr := c.opts.Logs.Read(instance, processes, after)
		if readErr != nil {
			return nil, fmt.Errorf("read the logs: %w", readErr)
		}
		return entries, nil
	}
	return out, err
}

// post sends a change to the daemon, starting it first when needed.
func (c *Client) post(ctx context.Context, path string, in any) error {
	if err := c.ensure(ctx); err != nil {
		return err
	}
	return c.send(ctx, http.MethodPost, path, in, &struct{}{})
}

// ensure returns once a daemon of this protocol answers.
func (c *Client) ensure(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, _startTimeout)
	defer cancel()
	ticker := time.NewTicker(_poll)
	defer ticker.Stop()
	var spawned time.Time
	for {
		var daemon hello
		err := c.send(ctx, http.MethodGet, _pathHello, nil, &daemon)
		switch {
		case errors.Is(err, errDown):
			if time.Since(spawned) >= _respawn {
				if err = c.opts.Spawn(ctx); err != nil {
					return fmt.Errorf("start the daemon: %w", err)
				}
				spawned = time.Now()
			}
		case err != nil:
			return err
		case daemon.Protocol == c.opts.Protocol:
			return nil
		case daemon.Protocol > c.opts.Protocol:
			return &core.Error{
				Code:    core.CodeConfig,
				Message: "the daemon is rig " + daemon.Version + ", which is newer than this rig",
				Next:    "upgrade rig",
			}
		default:
			if err = c.replace(ctx, daemon); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the daemon did not start, see %s in the state directory: %w", LogName, ctx.Err())
		case <-ticker.C:
		}
	}
}

// replace stops an older daemon, after saying what stops with it.
func (c *Client) replace(ctx context.Context, daemon hello) error {
	var running []core.ProcessStatus
	err := c.send(ctx, http.MethodGet, _pathProcesses, nil, &running)
	if errors.Is(err, errDown) {
		return nil
	}
	if err != nil {
		return err
	}
	message := "Restarting the rig daemon, which is rig " + daemon.Version + "."
	if len(running) > 0 {
		names := make([]string, len(running))
		for i, p := range running {
			names[i] = p.Key.Instance + "/" + p.Key.Name
		}
		slices.Sort(names)
		message += " This stops " + strings.Join(names, ", ") + "."
	}
	c.opts.Notify(message)
	err = c.send(ctx, http.MethodPost, _pathShutdown, nil, &struct{}{})
	if errors.Is(err, errDown) {
		return nil
	}
	return err
}

// send makes one request and decodes the answer into out.
func (c *Client) send(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode the request: %w", err)
		}
		body = bytes.NewReader(data)
	}
	// The host is not used: the transport always dials the socket.
	request, err := http.NewRequestWithContext(ctx, method, "http://rig"+path, body)
	if err != nil {
		return fmt.Errorf("ask the daemon: %w", err)
	}
	response, err := c.http.Do(request)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return errDown
	}
	if err != nil {
		return fmt.Errorf("ask the daemon: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		var f failure
		if err = json.NewDecoder(response.Body).Decode(&f); err != nil {
			return fmt.Errorf("the daemon answered %s", response.Status)
		}
		return &core.Error{Code: f.Code, Message: f.Message, Next: f.Next}
	}
	if err = json.NewDecoder(response.Body).Decode(out); err != nil {
		return fmt.Errorf("read the daemon's answer: %w", err)
	}
	return nil
}
