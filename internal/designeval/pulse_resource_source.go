// This file reads typed Pulse resources using the target's Story module.
package designeval

// pulseResourceSource is linked only when the target imports Story.
const pulseResourceSource = `package main

import (
	"fmt"
	"time"

	"github.com/goadesign/highbay/story/pulse"
	"goa.design/goa/v3/expr"
)

func pulseResourceAttributes() (map[string]c4PulseResource, error) {
	out := make(map[string]c4PulseResource)
	for _, stream := range pulse.Root.Streams {
		types := make(map[string]*expr.AttributeExpr)
		for _, event := range stream.Events {
			types[event.Topic] = pulsePayloadAttribute(event.PayloadType, event.PayloadTypeName)
		}
		out["pulse_stream/"+stream.Key] = c4PulseResource{
			operations: types, unbounded: stream.Retention == pulse.RetentionUnbounded, maxLen: stream.MaxLen,
		}
	}
	for _, pool := range pulse.Root.Pools {
		types := make(map[string]*expr.AttributeExpr)
		for _, job := range pool.Jobs {
			types[job.Key] = pulsePayloadAttribute(job.PayloadType, job.PayloadTypeName)
		}
		var grace time.Duration
		if pool.RecoveryGrace != "" {
			var err error
			grace, err = time.ParseDuration(pool.RecoveryGrace)
			if err != nil {
				return nil, fmt.Errorf("parse worker pool %q recovery grace: %w", pool.Key, err)
			}
		}
		out["pulse_pool/"+pool.Key] = c4PulseResource{
			operations: types, maxQueued: pool.MaxQueuedJobs, recoveryGrace: grace,
		}
	}
	return out, nil
}

func pulsePayloadAttribute(payload expr.UserType, name string) *expr.AttributeExpr {
	if payload == nil {
		payload = expr.Root.UserType(name)
	}
	if payload == nil {
		return nil
	}
	return &expr.AttributeExpr{Type: payload}
}
`
