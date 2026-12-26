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
	// _attempts is how often a change is sent to a daemon that goes away.
	_attempts = 3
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
	// Schema is the version of the registry this rig knows.
	Schema int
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
	if err := c.readable(ctx); err != nil {
		return nil, err
	}
	var out []core.ProcessStatus
	err := c.send(ctx, http.MethodGet, _pathProcesses+"?"+url.Values{"instance": {instance}}.Encode(), nil, &out)
	if errors.Is(err, errDown) {
		return nil, nil
	}
	return out, err
}

// Start has the daemon start a process, starting a daemon first when needed.
func (c *Client) Start(ctx context.Context, spec core.ProcessSpec) error {
	return c.post(ctx, _pathStart, spec)
}

// Follow has the daemon copy a file into the logs of an instance.
func (c *Client) Follow(ctx context.Context, instance string, source core.LogSource) error {
	return c.post(ctx, _pathFollow, follow{Instance: instance, Source: source})
}

// Stop stops everything of an instance. Without a daemon it starts one, which
// ends what an earlier one left running.
func (c *Client) Stop(ctx context.Context, instance string) error {
	return c.post(ctx, _pathStop, instanceOnly{Instance: instance})
}

// StopProcess stops one process.
func (c *Client) StopProcess(ctx context.Context, key core.ProcessKey) error {
	return c.post(ctx, _pathStopOne, key)
}

// Logs returns the lines of an instance after a sequence number, with a limit
// only the newest ones. It does not start a daemon.
func (c *Client) Logs(
	ctx context.Context, instance string, processes []string, after uint64, limit int,
) ([]core.LogEntry, error) {
	if err := c.readable(ctx); err != nil {
		return nil, err
	}
	query := url.Values{
		"instance": {instance}, "after": {strconv.FormatUint(after, 10)}, "limit": {strconv.Itoa(limit)},
	}
	query["process"] = processes
	var out []core.LogEntry
	err := c.send(ctx, http.MethodGet, _pathLogs+"?"+query.Encode(), nil, &out)
	if errors.Is(err, errDown) {
		entries, readErr := c.opts.Logs.Read(instance, processes, after, limit)
		if readErr != nil {
			return nil, fmt.Errorf("read the logs: %w", readErr)
		}
		return entries, nil
	}
	return out, err
}

// post sends a change to the daemon, starting it first when needed. A daemon
// that goes away meanwhile is asked again: every change can be made twice.
func (c *Client) post(ctx context.Context, path string, in any) error {
	var err error
	for range _attempts {
		if err = c.ensure(ctx); err != nil {
			return err
		}
		if err = c.send(ctx, http.MethodPost, path, in, &struct{}{}); !errors.Is(err, errDown) {
			return err
		}
	}
	return err
}

func (c *Client) level() level { return level{Protocol: c.opts.Protocol, Schema: c.opts.Schema} }

// readable fails for a daemon whose answers this rig may not understand.
func (c *Client) readable(ctx context.Context) error {
	var daemon hello
	err := c.send(ctx, http.MethodGet, _pathHello, nil, &daemon)
	if errors.Is(err, errDown) {
		return nil
	}
	if err != nil {
		return err
	}
	if c.level().olderThan(daemon.level) {
		return newer(daemon)
	}
	return nil
}

func newer(daemon hello) error {
	return &core.Error{
		Code:    core.CodeConfig,
		Message: "the daemon is rig " + daemon.Version + ", which is newer than this rig",
		Next:    "upgrade rig",
	}
}

// ensure returns once a daemon of this level answers.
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
		case daemon.level == c.level():
			return nil
		case c.level().olderThan(daemon.level):
			return newer(daemon)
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
	// The daemon refuses when another client has replaced it meanwhile.
	err = c.send(
		ctx,
		http.MethodPost,
		_pathShutdown,
		level{Protocol: c.opts.Protocol, Schema: c.opts.Schema},
		&struct{}{},
	)
	if errors.Is(err, errDown) {
		return nil
	}
	return err
}

// gone reports whether there was no daemon to answer, or one that stopped
// while being asked. Once connected, any failure to get an answer means the
// latter: the errors for it differ by platform and moment, and not all of them
// can be told apart.
func gone(err error) bool {
	if dial, ok := errors.AsType[*net.OpError](err); ok && dial.Op == "dial" {
		return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
			errors.Is(err, fs.ErrNotExist)
	}
	// A socket path that cannot be used is no daemon's doing.
	_, coded := errors.AsType[*core.Error](err)
	return !coded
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
	if err != nil && ctx.Err() == nil && gone(err) {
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
