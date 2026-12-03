package grpc

import (
	"errors"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Built-in rate limiting on edge gateways (TAS-50, features/RateLimiting.md).
//
// Each LLM's rules travel on its LLMConfig, in evaluation order; the counter
// storage settings of the snapshot's namespace travel once. Both count in the
// checksum (rules carry no timestamps; the Redis URL and password are
// encrypted with encryptForMicrogateway, whose ciphertexts the checksum
// replaces with digests), so a rule or settings change marks edges pending
// (topicLLMUpdated, topicRateLimitSettingsChanged).

// snapshotRateLimitRules returns the rate-limit rules of the LLMs, by LLM
// id, in evaluation order.
func snapshotRateLimitRules(db *gorm.DB, llms []models.LLM) (map[uint][]*pb.RateLimitRule, error) {
	ids := make([]uint, len(llms))
	for i, l := range llms {
		ids[i] = l.ID
	}
	rows, err := models.ListLLMRateLimitRulesFor(db, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uint][]*pb.RateLimitRule, len(llms))
	for _, r := range rows {
		out[r.LLMID] = append(out[r.LLMID], &pb.RateLimitRule{
			Name:          r.Name,
			Enabled:       r.Enabled,
			Action:        r.Action,
			LimitType:     r.LimitType,
			LimitValue:    int64(r.LimitValue),
			WindowSeconds: int32(r.WindowSeconds),
			Models:        r.Models,
			Match:         r.Match,
			Dimensions:    r.Dimensions,
			CounterGroup:  r.CounterGroup,
			Position:      int32(r.Position),
		})
	}
	return out, nil
}

// snapshotRateLimitSettings returns the settings for a (canonical) namespace:
// its own row, else the default row, else nil (edges count in memory). The
// password is resolved like an LLM key (secrets.CredentialRefForEdge: a
// reference the hub cannot resolve goes as refused-credential-reference,
// which edges never use); the URL is never resolved. Both are encrypted. Settings that cannot be read or
// encrypted are left out, and logged: edges then count in memory.
func (s *ControlServer) snapshotRateLimitSettings(namespace string) *pb.RateLimitSettings {
	row, err := models.GetRateLimitSettings(s.db, namespace)
	if errors.Is(err, gorm.ErrRecordNotFound) && models.RateLimitSettingsNamespace(namespace) != "" {
		row, err = models.GetRateLimitSettings(s.db, "")
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		logger.Log.Error().Err(err).Str("namespace", namespace).Msg("Failed to read rate-limit settings - edges count in memory")
		return nil
	}
	// The URL is not a reference field: saving one needs no secrets read,
	// so a reference in it is never resolved here. A whole-URL reference
	// goes out refused (the edge counts in memory and logs it); one inside
	// the URL's userinfo goes as written, and the edge refuses it before
	// dialing.
	redisURL := row.RedisURL
	if secrets.IsReference(redisURL) {
		redisURL = secrets.RefusedCredential
	}
	url, err := s.encryptForMicrogateway(redisURL)
	if err != nil {
		logger.Log.Error().Err(err).Str("namespace", namespace).Msg("Failed to encrypt the rate-limit Redis URL - edges count in memory")
		return nil
	}
	password, err := s.encryptForMicrogateway(secrets.CredentialRefForEdge(row.RedisPassword))
	if err != nil {
		logger.Log.Error().Err(err).Str("namespace", namespace).Msg("Failed to encrypt the rate-limit Redis password - edges count in memory")
		return nil
	}
	return &pb.RateLimitSettings{
		Namespace:              row.Namespace,
		Backend:                row.Backend,
		RedisUrlEncrypted:      url,
		RedisPasswordEncrypted: password,
		FailOpen:               row.FailOpen,
	}
}
