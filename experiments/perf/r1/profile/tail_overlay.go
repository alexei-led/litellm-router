// This file is added to cmd/router only by the perf overlay builder.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime/pprof"
	"sync/atomic"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/server"
	"github.com/redis/go-redis/v9"
)

type r1Span struct {
	stage, attempt string
	start          time.Time
	elapsed        time.Duration
}

type r1TailLog struct {
	origin time.Time
	rows   chan r1Span
	stop   chan struct{}
	done   chan error
	drops  atomic.Uint64
}

func newR1TailLog(path string) (*r1TailLog, error) {
	if path == "" {
		return nil, nil
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	log := &r1TailLog{origin: time.Now(), rows: make(chan r1Span, 16384), stop: make(chan struct{}), done: make(chan error, 1)}
	go log.write(file)
	return log, nil
}

func (log *r1TailLog) write(file *os.File) {
	out := bufio.NewWriterSize(file, 64<<10)
	var err error
	write := func(row r1Span) {
		if err == nil {
			_, err = fmt.Fprintf(out, "%s\t%s\t%d\t%d\n", row.stage, row.attempt, log.origin.UnixNano()+row.start.Sub(log.origin).Nanoseconds(), row.elapsed.Nanoseconds())
		}
	}
	defer func() { log.done <- errors.Join(err, out.Flush(), file.Close()) }()
	for {
		select {
		case row := <-log.rows:
			write(row)
		case <-log.stop:
			for {
				select {
				case row := <-log.rows:
					write(row)
				default:
					return
				}
			}
		}
	}
}

func (log *r1TailLog) close() error {
	if log == nil {
		return nil
	}
	close(log.stop)
	err := <-log.done
	if n := log.drops.Load(); n != 0 {
		return errors.Join(err, fmt.Errorf("R1 tail log dropped %d spans", n))
	}
	return err
}

func (log *r1TailLog) observe(stage, attempt string, start time.Time) {
	row := r1Span{stage, attempt, start, time.Since(start)}
	select {
	case log.rows <- row:
	default:
		log.drops.Add(1)
	}
}

type r1RequestLog struct {
	log     *r1TailLog
	attempt string // set on the handler goroutine after the contract decoder validates it
}

type r1RequestKey struct{}
type r1AttemptKey struct{}

func (log *r1TailLog) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if log == nil || r.URL.Path != "/v1/route" {
			next.ServeHTTP(w, r)
			return
		}
		request := &r1RequestLog{log: log}
		start := time.Now()
		defer func() {
			if request.attempt != "" {
				log.observe("handler", request.attempt, start)
			}
		}()
		pprof.Do(context.WithValue(r.Context(), r1RequestKey{}, request), pprof.Labels("r1_stage", "handler"), func(ctx context.Context) {
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
}

type r1Flow struct{ server.Flow }

func (f r1Flow) Route(ctx context.Context, req contract.RouteRequest) (reply contract.RouteReply, err error) {
	request, _ := ctx.Value(r1RequestKey{}).(*r1RequestLog)
	if request == nil {
		return f.Flow.Route(ctx, req)
	}
	request.attempt = req.AttemptID
	start := time.Now()
	defer request.log.observe("flow", req.AttemptID, start)
	pprof.Do(context.WithValue(ctx, r1AttemptKey{}, req.AttemptID), pprof.Labels("r1_stage", "flow"), func(ctx context.Context) {
		reply, err = f.Flow.Route(ctx, req)
	})
	return reply, err
}

type r1RedisHook struct{}

func (r1RedisHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (r1RedisHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		return r1Redis(ctx, "redis/"+cmd.Name(), func(ctx context.Context) error { return next(ctx, cmd) })
	}
}

func (r1RedisHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		return r1Redis(ctx, "redis/pipeline", func(ctx context.Context) error { return next(ctx, cmds) })
	}
}

func r1Redis(ctx context.Context, stage string, next func(context.Context) error) (err error) {
	request, _ := ctx.Value(r1RequestKey{}).(*r1RequestLog)
	attempt, _ := ctx.Value(r1AttemptKey{}).(string)
	if request == nil || attempt == "" {
		return next(ctx)
	}
	start := time.Now()
	defer request.log.observe(stage, attempt, start)
	pprof.Do(ctx, pprof.Labels("r1_stage", "redis_client"), func(ctx context.Context) {
		err = next(ctx)
	})
	return err
}
