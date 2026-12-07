package trafficgen

import (
	"context"
	"fmt"
	"time"

	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// PulseOptions shape the edge analytics pulses built from records.
type PulseOptions struct {
	EdgeID    string
	Namespace string
	// BootID gives every pulse an identity (edge, boot, sequence), so the
	// hub stores each at most once. Required: a pulse without one goes
	// through the background writer, and a replay would double its rows.
	BootID string
	// FirstSeq is the first pulse's sequence number (1 when 0); pulses
	// built in two parts (a late flush) continue the numbering.
	FirstSeq uint64
	// BatchSize is the events per pulse (DefaultBatchSize when 0).
	BatchSize int
}

// DefaultBootID is the boot ID for a scenario and seed: the same on every
// run, so a run sent again (or a --replay) is acknowledged without being
// stored a second time.
func DefaultBootID(ds *Dataset) string {
	return fmt.Sprintf("spend-traffic-%s-%d", ds.Scenario, ds.Seed)
}

// Split returns the Dataset's records before at and those at or after it:
// the second part is what a late flush holds back.
func (ds *Dataset) Split(at time.Time) (before, after []Record) {
	for i, r := range ds.Records {
		if !r.Time.Before(at) {
			return ds.Records[:i], ds.Records[i:]
		}
	}
	return ds.Records, nil
}

// Pulses builds the analytics pulses a Microgateway would send for records
// (a part of ds.Records, or all of them), in order.
func Pulses(ds *Dataset, ids *IDs, records []Record, opts PulseOptions) ([]*pb.AnalyticsPulse, error) {
	if opts.BootID == "" {
		return nil, fmt.Errorf("a boot ID is required")
	}
	if opts.EdgeID == "" {
		opts.EdgeID = "spend-traffic"
	}
	if opts.BatchSize <= 0 {
		opts.BatchSize = DefaultBatchSize
	}
	seq := max(opts.FirstSeq, 1)
	var pulses []*pb.AnalyticsPulse
	for i := 0; i < len(records); i += opts.BatchSize {
		part := records[i:min(i+opts.BatchSize, len(records))]
		events := make([]*pb.AnalyticsEvent, len(part))
		for j, r := range part {
			events[j] = &pb.AnalyticsEvent{
				RequestId:       fmt.Sprintf("%s-%d", opts.BootID, r.Seq),
				AppId:           uint32(ids.Apps[r.App]),
				LlmId:           uint32(ids.LLMs[r.LLM]),
				UserId:          uint32(ds.owner),
				ModelName:       r.Model,
				Vendor:          r.Vendor,
				Endpoint:        "/v1/chat/completions",
				Method:          "POST",
				StatusCode:      200,
				RequestTokens:   uint32(r.PromptTokens),
				ResponseTokens:  uint32(r.ResponseTokens),
				TotalTokens:     uint32(r.PromptTokens + r.ResponseTokens),
				Cost:            r.Cost,
				Currency:        r.Currency,
				InteractionType: "proxy",
				Timestamp:       timestamppb.New(r.Time),
			}
		}
		pulses = append(pulses, &pb.AnalyticsPulse{
			EdgeId:          opts.EdgeID,
			EdgeNamespace:   opts.Namespace,
			BootId:          opts.BootID,
			SequenceNumber:  seq,
			PulseTimestamp:  timestamppb.New(part[len(part)-1].Time),
			TotalRecords:    uint32(len(events)),
			AnalyticsEvents: events,
		})
		seq++
	}
	return pulses, nil
}

// PulseSender delivers one pulse: ControlServer.SendAnalyticsPulse in
// process, or a gRPC client call to the hub.
type PulseSender func(ctx context.Context, p *pb.AnalyticsPulse) (*pb.AnalyticsPulseResponse, error)

// SendPulses sends the pulses in order and stops at the first failure.
// With replay each pulse is sent a second time straight after: the hub
// must acknowledge the repeat without storing it.
func SendPulses(ctx context.Context, send PulseSender, pulses []*pb.AnalyticsPulse, replay bool) error {
	for _, p := range pulses {
		for try := 0; try < 1+boolInt(replay); try++ {
			resp, err := send(ctx, p)
			if err != nil {
				return fmt.Errorf("pulse %d: %w", p.SequenceNumber, err)
			}
			if !resp.GetSuccess() {
				return fmt.Errorf("pulse %d not accepted: %s", p.SequenceNumber, resp.GetMessage())
			}
		}
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
