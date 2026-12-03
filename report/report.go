// Package report defines the subscription and report envelope for measurement
// records, and record framing for streaming delivery. It has no transport
// dependency; file delivery is out of scope.
package report

import (
	"time"

	"github.com/sebrandon1/rosetta/project"
)

// Subscription describes what a consumer asked for.
type Subscription struct {
	ID            string   `json:"subscriptionId"`
	Consumer      string   `json:"consumer,omitempty"`
	DefinitionIDs []string `json:"performanceMeasureDefinitionIds,omitempty"`
}

// Envelope is one collection interval's report: which job produced it, when it
// was collected, the dimensions that apply to every record, and the records.
type Envelope struct {
	SubscriptionID string            `json:"subscriptionId,omitempty"`
	JobID          string            `json:"performanceMeasurementJobId,omitempty"`
	CollectedAt    time.Time         `json:"collectedAt"`
	Dimensions     map[string]string `json:"measurementDimensions,omitempty"`
	Records        []project.Record  `json:"records"`
}

// Frame is one piece of a streamed envelope.
type Frame struct {
	Sequence int              `json:"sequence"`
	Last     bool             `json:"last"`
	Records  []project.Record `json:"records"`
}

// New builds an envelope for one collection interval.
func New(sub Subscription, jobID string, at time.Time, records []project.Record) Envelope {
	return Envelope{
		SubscriptionID: sub.ID,
		JobID:          jobID,
		CollectedAt:    at,
		Records:        records,
	}
}

// Frames pages the envelope's records into frames of at most size records.
// A non-positive size puts every record in one frame. An empty envelope still
// produces one empty, final frame.
func (e Envelope) Frames(size int) []Frame {
	if len(e.Records) == 0 {
		return []Frame{{Sequence: 0, Last: true}}
	}
	if size <= 0 {
		size = len(e.Records)
	}
	frames := make([]Frame, 0, (len(e.Records)+size-1)/size)
	for start := 0; start < len(e.Records); start += size {
		end := min(start+size, len(e.Records))
		frames = append(frames, Frame{
			Sequence: len(frames),
			Last:     end == len(e.Records),
			Records:  e.Records[start:end],
		})
	}
	return frames
}

// ApplyDimensions copies envelope-level dimensions onto records that do not
// override them, so a consumer can read either level.
func (e *Envelope) ApplyDimensions() {
	if len(e.Dimensions) == 0 {
		return
	}
	for i := range e.Records {
		dims := e.Records[i].MeasurementDimensions
		if dims == nil {
			dims = make(map[string]string, len(e.Dimensions))
			e.Records[i].MeasurementDimensions = dims
		}
		for k, v := range e.Dimensions {
			if _, ok := dims[k]; !ok {
				dims[k] = v
			}
		}
	}
}
