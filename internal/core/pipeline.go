package core

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/d1agnoze/docker-ld-otpl/internal/telemetry"
	"github.com/prometheus/client_golang/prometheus"
)

// Pipeline carries the logs of one source (a container) from Input to the endpoint.
// Input never blocks on the network: records go to a bounded queue and are dropped when it is full.
type Pipeline struct {
	cfg   Config
	name  string
	proc  *Processor
	queue Queue

	exp     Exporter
	release func()

	ml map[string]*aggregator // per stream; only touched by the Input goroutine

	ctx        context.Context // export context, cancelled when the shutdown timeout runs out
	cancel     context.CancelFunc
	senderDone chan struct{}
	closeOnce  sync.Once

	m pipelineMetrics
}

type pipelineMetrics struct {
	dropQueueFull, dropFailed, dropRejected, dropShutdown prometheus.Counter
	exported                                              prometheus.Counter
	reqOK, reqRetryable, reqPermanent                     prometheus.Counter
	retries, parseErrors, truncated                       prometheus.Counter
	queueRecords, queueBytes                              prometheus.Gauge
	exportDuration                                        prometheus.Observer
}

func newPipelineMetrics(name, protocol string) pipelineMetrics {
	t := telemetry.RecordsDropped
	return pipelineMetrics{
		dropQueueFull:  t.WithLabelValues(name, "queue_full"),
		dropFailed:     t.WithLabelValues(name, "export_failed"),
		dropRejected:   t.WithLabelValues(name, "rejected"),
		dropShutdown:   t.WithLabelValues(name, "shutdown"),
		exported:       telemetry.RecordsExported.WithLabelValues(name),
		reqOK:          telemetry.ExportRequests.WithLabelValues(name, "success"),
		reqRetryable:   telemetry.ExportRequests.WithLabelValues(name, "retryable_error"),
		reqPermanent:   telemetry.ExportRequests.WithLabelValues(name, "permanent_error"),
		retries:        telemetry.ExportRetries.WithLabelValues(name),
		parseErrors:    telemetry.ParseErrors.WithLabelValues(name),
		truncated:      telemetry.LinesTruncated.WithLabelValues(name),
		queueRecords:   telemetry.QueueRecords.WithLabelValues(name),
		queueBytes:     telemetry.QueueBytes.WithLabelValues(name),
		exportDuration: telemetry.ExportDuration.WithLabelValues(protocol),
	}
}

// NewPipeline starts a pipeline. name labels its metrics and logs; base holds the resource
// attributes of the source. The exporter comes from pool, shared with other pipelines.
func NewPipeline(cfg Config, name string, base []Attr, pool *ExporterPool) (*Pipeline, error) {
	exp, release, err := pool.Acquire(cfg.ExportConfig)
	if err != nil {
		return nil, err
	}
	p := &Pipeline{
		cfg: cfg, name: name, exp: exp, release: release,
		senderDone: make(chan struct{}),
		m:          newPipelineMetrics(name, exp.Protocol()),
	}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	p.proc = NewProcessor(&p.cfg, base)
	p.proc.OnParseError = p.m.parseErrors.Inc
	p.queue = NewMemQueue(cfg.QueueSize, func(n, b int) {
		p.m.queueRecords.Set(float64(n))
		p.m.queueBytes.Set(float64(b))
	})
	if newRule(&p.cfg) != nil {
		p.ml = map[string]*aggregator{}
	}
	go p.runSender()
	return p, nil
}

// Input takes one complete line. t is when the runtime saw it, in Unix nanoseconds. The line is
// not retained. Input must be called from one goroutine at a time.
func (p *Pipeline) Input(line []byte, stream string, t int64, truncated bool) {
	if truncated {
		p.m.truncated.Inc()
	}
	if p.ml == nil {
		p.emit(line, stream, t, truncated)
		return
	}
	a, ok := p.ml[stream]
	if !ok {
		flushes := map[string]prometheus.Counter{}
		a = &aggregator{
			rule: newRule(&p.cfg), timeout: p.cfg.MultilineTimeout,
			maxLines: p.cfg.MultilineMaxLines, maxSize: p.cfg.MaxLineSize,
			stream: stream, emit: p.emit,
			flushed: func(reason string) {
				c, ok := flushes[reason] // called with the aggregator's lock held
				if !ok {
					c = telemetry.MultilineFlushes.WithLabelValues(p.name, reason)
					flushes[reason] = c
				}
				c.Inc()
			},
		}
		p.ml[stream] = a
	}
	a.add(line, t, truncated)
}

func (p *Pipeline) emit(line []byte, stream string, t int64, truncated bool) {
	rec := p.proc.Process(line, stream, t, truncated)
	if !p.queue.Push(rec) {
		p.m.dropQueueFull.Inc()
		telemetry.Log.Warn(p.name+"/queue_full", "queue full, dropping logs",
			"container", p.name, "queue_bytes", p.cfg.QueueSize)
	}
}

// Close flushes what is buffered and waits for it to be sent, at most cfg.ShutdownTimeout.
// No Input may follow.
func (p *Pipeline) Close() {
	p.closeOnce.Do(func() {
		for _, a := range p.ml {
			a.close()
		}
		p.queue.Close()
		timer := time.NewTimer(p.cfg.ShutdownTimeout)
		defer timer.Stop()
		select {
		case <-p.senderDone:
		case <-timer.C:
			p.cancel() // abort exports and retries; what is left is counted as dropped
			<-p.senderDone
		}
		p.cancel()
		p.release()
	})
}

func (p *Pipeline) runSender() {
	defer close(p.senderDone)
	sem := make(chan struct{}, p.cfg.MaxInflight)
	var wg sync.WaitGroup
	for {
		batch, ok := p.queue.PopBatch(p.ctx, p.cfg.BatchSize, p.cfg.BatchMaxBytes, p.cfg.BatchTimeout)
		if len(batch) > 0 {
			sem <- struct{}{}
			wg.Add(1)
			go func() {
				defer func() { <-sem; wg.Done() }()
				p.send(batch)
			}()
		}
		if !ok {
			break
		}
	}
	wg.Wait()
	// Anything still queued after a cancelled shutdown is lost.
	if n := p.queue.Len(); n > 0 {
		p.m.dropShutdown.Add(float64(n))
	}
}

const (
	backoffInitial = time.Second
	backoffMax     = 30 * time.Second
)

func (p *Pipeline) send(batch []Record) {
	n := float64(len(batch))
	telemetry.BatchRecords.Observe(n)
	req := buildRequest(batch)
	start := time.Now()
	backoff := backoffInitial
	for {
		ctx, cancel := context.WithTimeout(p.ctx, p.cfg.Timeout)
		t0 := time.Now()
		rejected, err := p.exp.Export(ctx, req)
		cancel()
		p.m.exportDuration.Observe(time.Since(t0).Seconds())

		if err == nil {
			p.m.reqOK.Inc()
			p.m.exported.Add(n - float64(rejected))
			if rejected > 0 {
				p.m.dropRejected.Add(float64(rejected))
				telemetry.Log.Warn(p.name+"/partial", "endpoint rejected some records",
					"container", p.name, "rejected", rejected)
			}
			return
		}
		var re *RetryableError
		if !errors.As(err, &re) {
			p.m.reqPermanent.Inc()
			p.m.dropRejected.Add(n)
			telemetry.Log.Warn(p.name+"/permanent", "export failed, dropping batch",
				"container", p.name, "records", len(batch), "error", err)
			return
		}
		p.m.reqRetryable.Inc()
		if p.ctx.Err() != nil {
			p.m.dropShutdown.Add(n)
			return
		}
		wait := re.After
		if wait <= 0 {
			wait = jitter(backoff)
			backoff = min(backoff*2, backoffMax)
		}
		if time.Since(start)+wait > p.cfg.RetryMaxElapsed {
			p.m.dropFailed.Add(n)
			telemetry.Log.Warn(p.name+"/retry", "export kept failing, dropping batch",
				"container", p.name, "records", len(batch), "error", err)
			return
		}
		telemetry.Log.Warn(p.name+"/retrying", "export failed, retrying",
			"container", p.name, "in", wait.String(), "error", err)
		p.m.retries.Inc()
		select {
		case <-time.After(wait):
		case <-p.ctx.Done():
			p.m.dropShutdown.Add(n)
			return
		}
	}
}

// jitter spreads d by ±50%.
func jitter(d time.Duration) time.Duration {
	return d/2 + time.Duration(rand.Int64N(int64(d)))
}
