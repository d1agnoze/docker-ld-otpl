package dockerdriver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"syscall"
	"time"

	"github.com/containerd/fifo"
	"github.com/d1agnoze/docker-ld-otpl/internal/core"
	"github.com/d1agnoze/docker-ld-otpl/internal/telemetry"
)

// Driver is the log driver: one pipeline per container, keyed by its FIFO.
type Driver struct {
	pool *core.ExporterPool

	mu    sync.Mutex
	logs  map[string]*containerLog
	names map[string]int // live pipelines per container name, to know when to drop its metrics
	wg    sync.WaitGroup

	// stopGrace is how long to keep reading after StopLogging before closing the FIFO.
	stopGrace time.Duration
}

func NewDriver() *Driver {
	return &Driver{
		pool:      core.NewExporterPool(),
		logs:      map[string]*containerLog{},
		names:     map[string]int{},
		stopGrace: 10 * time.Second,
	}
}

type containerLog struct {
	name     string
	stream   io.ReadCloser
	pipeline *core.Pipeline
	partials *partials
	stopping chan struct{}
	stopOnce sync.Once
	done     chan struct{}
}

// StartLogging validates the container's options and starts reading its FIFO. A bad option
// is returned as an error, so the container does not start.
func (d *Driver) StartLogging(file string, info Info) error {
	cfg, err := core.ParseOptions(info.Config)
	if err != nil {
		return fmt.Errorf("docker-ld-otpl: %w", err)
	}
	base, err := resourceAttrs(&info)
	if err != nil {
		return fmt.Errorf("docker-ld-otpl: %w", err)
	}
	name := info.Name()
	if name == "" {
		name = info.ContainerID
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stream, err := fifo.OpenFifo(ctx, file, syscall.O_RDONLY, 0o700)
	if err != nil {
		return fmt.Errorf("docker-ld-otpl: open %s: %w", file, err)
	}
	p, err := core.NewPipeline(cfg, name, base, d.pool)
	if err != nil {
		_ = stream.Close()
		return fmt.Errorf("docker-ld-otpl: %w", err)
	}

	cl := &containerLog{
		name: name, stream: stream, pipeline: p, partials: newPartials(cfg.MaxLineSize),
		stopping: make(chan struct{}), done: make(chan struct{}),
	}
	d.mu.Lock()
	if old, ok := d.logs[file]; ok { // Docker never reuses a FIFO; be safe anyway
		old.stop(0)
	}
	d.logs[file] = cl
	d.names[name]++
	d.mu.Unlock()
	telemetry.ContainersActive.Inc()

	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		cl.read()
		d.finish(file, cl)
	}()
	slog.Info("start logging", "container", name, "id", info.ContainerID, "endpoint", cfg.Endpoint, "protocol", cfg.Protocol)
	return nil
}

// StopLogging returns at once. Docker closes the FIFO right after, so the reader drains what
// is left, then the pipeline flushes in the background.
func (d *Driver) StopLogging(file string) {
	d.mu.Lock()
	cl, ok := d.logs[file]
	d.mu.Unlock()
	if ok {
		cl.stop(d.stopGrace)
	}
}

func (d *Driver) finish(file string, cl *containerLog) {
	d.mu.Lock()
	if d.logs[file] == cl {
		delete(d.logs, file)
	}
	d.names[cl.name]--
	last := d.names[cl.name] == 0
	if last {
		delete(d.names, cl.name)
	}
	d.mu.Unlock()
	telemetry.ContainersActive.Dec()
	if last {
		telemetry.Forget(cl.name)
	}
	slog.Info("stop logging", "container", cl.name)
}

// Shutdown stops every container's logging and waits for the pipelines to flush.
func (d *Driver) Shutdown() {
	d.mu.Lock()
	for _, cl := range d.logs {
		cl.stop(0)
	}
	d.mu.Unlock()
	d.wg.Wait()
}

// stop closes the FIFO after grace if Docker has not closed its end by then.
func (cl *containerLog) stop(grace time.Duration) {
	cl.stopOnce.Do(func() {
		close(cl.stopping)
		go func() {
			select {
			case <-cl.done:
			case <-time.After(grace):
				_ = cl.stream.Close()
			}
		}()
	})
}

func (cl *containerLog) read() {
	defer close(cl.done)
	dec := newEntryDecoder(cl.stream)
	lines := telemetry.LinesReceived.WithLabelValues(cl.name)
	bytes := telemetry.BytesReceived.WithLabelValues(cl.name)
	var e logEntry
	for {
		err := dec.next(&e)
		if err != nil {
			if !errors.Is(err, io.EOF) { // after StopLogging, a closed FIFO is expected
				select {
				case <-cl.stopping:
				default:
					slog.Error("read log stream", "container", cl.name, "error", err)
				}
			}
			break
		}
		line, t, truncated, ok := cl.partials.add(&e)
		if !ok {
			continue
		}
		lines.Inc()
		bytes.Add(float64(len(line)))
		cl.pipeline.Input(line, e.Source, t, truncated)
	}
	cl.partials.flush(func(line []byte, stream string, t int64, truncated bool) {
		lines.Inc()
		bytes.Add(float64(len(line)))
		cl.pipeline.Input(line, stream, t, truncated)
	})
	_ = cl.stream.Close()
	cl.pipeline.Close()
}
