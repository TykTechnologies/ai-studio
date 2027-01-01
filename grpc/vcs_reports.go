package grpc

import (
	"context"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// maxVCSReportSessions is how many sessions one LookupVCSReports can name.
const maxVCSReportSessions = 100

// LookupVCSReports tells an edge on which repository sessions work, as reported by
// tyk-ai (TAS-114). It answers for Apps that exist and that the namespace of the
// edge's credential serves. For every other session, as for one without a report,
// there is no answer: the edge cannot tell them apart.
//
// An edge has to name App, user and session, and cannot list any. For a global App,
// every edge can ask, also about a session that only another edge served: each of
// them is trusted with the App's credentials already.
//
// It changes nothing: what keeps a report is a call that is stored.
func (s *ControlServer) LookupVCSReports(ctx context.Context, req *pb.VCSReportsRequest) (*pb.VCSReportsResponse, error) {
	namespace, err := s.callerNamespace(ctx, req.EdgeNamespace, req.EdgeId)
	if err != nil {
		return nil, err
	}
	if len(req.Sessions) > maxVCSReportSessions {
		return nil, status.Errorf(codes.InvalidArgument, "at most %d sessions", maxVCSReportSessions)
	}
	out := &pb.VCSReportsResponse{}
	if !s.namespaceLicensed(namespace) {
		return out, nil
	}
	db, now := s.db.WithContext(ctx), time.Now()
	failed := func(err error) (*pb.VCSReportsResponse, error) {
		logger.Log.Error().Err(err).Str("edge_id", req.EdgeId).Int("sessions", len(req.Sessions)).Msg("Reports of working copies not read for an edge")
		return nil, status.Error(codes.Unavailable, "the reports could not be read; retry")
	}
	if has, err := s.vcsReports.Any(db, now); err != nil {
		return failed(err)
	} else if !has {
		return out, nil
	}

	var apps []uint32
	for _, session := range req.Sessions {
		apps = append(apps, session.GetAppId())
	}
	var served []uint // a deleted App is not
	if err := snapshotApps(db.Model(&models.App{}), namespace).Where("id IN ?", apps).Pluck("id", &served).Error; err != nil {
		return failed(err)
	}
	serves := make(map[uint]bool, len(served))
	for _, id := range served {
		serves[id] = true
	}
	key := func(session *pb.VCSReportSession) (models.SessionKey, bool) {
		id, ok := authidentity.SessionID(session.GetSessionId())
		k := models.SessionKey{AppID: uint(session.GetAppId()), UserID: uint(session.GetUserId()), SessionID: id}
		return k, ok && k.UserID != 0 && serves[k.AppID]
	}
	var keys []models.SessionKey
	for _, session := range req.Sessions {
		if k, ok := key(session); ok {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return out, nil
	}
	reports, err := models.PeekVCSReports(db, keys, now)
	if err != nil {
		return failed(err)
	}
	for i, session := range req.Sessions {
		if k, ok := key(session); ok {
			if ref, ok := reports[k]; ok {
				out.Reports = append(out.Reports, &pb.VCSReport{Session: uint32(i), Type: ref.Type, Repository: ref.Repository, Revision: ref.Revision})
			}
		}
	}
	return out, nil
}
