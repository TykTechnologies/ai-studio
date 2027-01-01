package bypassfindings

import (
	"cmp"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/services/vendorusage"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// sighting is what one finding is about, on the days of a pass.
type sighting struct {
	Type          models.BypassType
	Vendor, Actor string
	AgentType     string
	UserID        uint
	Details       []string
	First, Last   time.Time // UTC days
}

type subject struct {
	Type                     models.BypassType
	Vendor, Actor, AgentType string
	UserID                   uint // 0 with an Actor
}

// sightings collects them, one per finding. Days have to be added in order.
type sightings map[subject]*sighting

func (s sightings) add(on sighting, day time.Time, detail string) {
	k := subject{on.Type, on.Vendor, on.Actor, on.AgentType, on.UserID}
	if on.Actor != "" {
		k.UserID = 0
	}
	at := s[k]
	if at == nil || at.UserID != on.UserID { // now someone else has the address
		on.First = day
		at = &on
		s[k] = at
	}
	at.Last = day
	if detail != "" && !slices.Contains(at.Details, detail) {
		at.Details = append(at.Details, detail)
	}
}

func (s sightings) sorted() []*sighting {
	out := make([]*sighting, 0, len(s))
	for _, v := range s {
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b *sighting) int {
		return cmp.Or(cmp.Compare(a.Type, b.Type), cmp.Compare(a.Vendor, b.Vendor), cmp.Compare(a.Actor, b.Actor),
			cmp.Compare(a.AgentType, b.AgentType), cmp.Compare(a.UserID, b.UserID))
	})
	return out
}

// product says how the use of a vendor's product shows on the gateway.
type product struct {
	agentType string
	// detected: the gateway knows the agent's calls. Of the others any call of
	// the user counts.
	detected bool
	// feature is the part of the product that was used, if the vendor says it. The
	// finding names it.
	feature string
}

var products = map[string]product{
	"claude_code": {agentType: models.AgentTypeClaudeCode, detected: true},
	"codex":       {agentType: models.AgentTypeCodex, detected: true},
	"grok_build":  {agentType: "grok_build"},
	"copilot":     {agentType: models.AgentTypeCopilot},
	// Use that GitHub counts no amounts for.
	"copilot_agent":         {agentType: models.AgentTypeCopilot, feature: "agent mode"},
	"copilot_app":           {agentType: models.AgentTypeCopilot, feature: "Copilot app"},
	"copilot_byok":          {agentType: models.AgentTypeCopilot, feature: "own model key"},
	"copilot_chat":          {agentType: models.AgentTypeCopilot, feature: "chat"},
	"copilot_cli":           {agentType: models.AgentTypeCopilot, feature: "Copilot CLI"},
	"copilot_cloud_agent":   {agentType: models.AgentTypeCopilot, feature: "cloud agent"},
	"copilot_code_review":   {agentType: models.AgentTypeCopilot, feature: "code review"},
	"copilot_vscode_agents": {agentType: models.AgentTypeCopilot, feature: "agents in VS Code"},
	"openai_api":            {}, // the vendor doesn't say with which program
}

type vendorActor struct{ vendor, actor string }

// atVendors adds who used an agent at its vendor on a day without a call through a
// gateway, and the keys and other identities that vendors report. Days before a
// connector was made are not looked at.
func (s sightings) atVendors(db *gorm.DB, from, to time.Time) error {
	connectors, err := vendorusage.List(db)
	if err != nil {
		return err
	}
	made := map[uint]time.Time{}
	for _, c := range connectors {
		made[c.ID] = models.UTCDay(c.CreatedAt)
	}
	var gateways []models.BypassFinding
	if err := db.Select("vendor", "actor").Where("status = ? AND actor <> ''", models.BypassGateway).Find(&gateways).Error; err != nil {
		return err
	}
	own := map[vendorActor]bool{}
	for _, g := range gateways {
		own[vendorActor{g.Vendor, g.Actor}] = true
	}
	// Day by day, since a vendor can report several rows per user and day.
	for day := from; day.Before(to); day = day.AddDate(0, 0, 1) {
		var rows []models.VendorUsageDay
		if err := db.Select("connector_id", "vendor", "product", "actor_type", "actor").
			Where("day >= ? AND day < ? AND actor <> '' AND product NOT IN ?", day, day.AddDate(0, 0, 1), models.VendorCostProducts).Order("id").Find(&rows).Error; err != nil {
			return err
		}
		rows = slices.DeleteFunc(rows, func(r models.VendorUsageDay) bool {
			start, there := made[r.ConnectorID]
			return !there || day.Before(start) || own[vendorActor{r.Vendor, r.Actor}]
		})
		if err := s.atVendorsOn(db, day, rows); err != nil {
			return err
		}
	}
	return nil
}

// atVendorsOn is atVendors for the rows of a day.
func (s sightings) atVendorsOn(db *gorm.DB, day time.Time, rows []models.VendorUsageDay) error {
	if len(rows) == 0 {
		return nil
	}
	actors := map[string][]string{}
	for _, r := range rows {
		if r.ActorType == models.VendorActorUser {
			actors[r.Vendor] = append(actors[r.Vendor], r.Actor)
		}
	}
	people := map[string]*vendorusage.People{}
	for vendor, a := range actors {
		slices.Sort(a)
		var err error
		if people[vendor], err = vendorusage.LoadPeople(db, vendor, slices.Compact(a)); err != nil {
			return err
		}
	}
	calls, err := gatewayCalls(db, day)
	if err != nil {
		return err
	}
	for _, r := range rows {
		p := products[r.Product]
		on := sighting{Type: models.BypassUnknownKey, Vendor: r.Vendor, Actor: r.Actor, AgentType: p.agentType}
		if r.ActorType == models.VendorActorUser {
			on.Type, on.UserID = models.BypassNotOnGateway, people[r.Vendor].UserID(r.Actor, day)
			agent := ""
			if p.detected {
				agent = p.agentType
			}
			if on.UserID != 0 && calls[call{on.UserID, agent}] {
				continue
			}
		}
		s.add(on, day, p.feature)
	}
	return nil
}

// call is that a user had a call with an agent type ("" for any).
type call struct {
	user      uint
	agentType string
}

// gatewayCalls returns who called through a gateway on a day. An App's owner is
// not its caller: only the user of the request counts.
func gatewayCalls(db *gorm.DB, day time.Time) (map[call]bool, error) {
	usage, err := models.ReadUsage(db, day, day.AddDate(0, 0, 1))
	if err != nil {
		return nil, err
	}
	var rows []struct {
		UserID    uint
		AgentType string
	}
	if err := usage.Query.Select("identity_user_id AS user_id, COALESCE(agent_type_id, '') AS agent_type").
		Where("identity_user_id IS NOT NULL").Group("identity_user_id, COALESCE(agent_type_id, '')").Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := map[call]bool{}
	for _, r := range rows {
		out[call{r.UserID, ""}] = true
		if r.AgentType != "" {
			out[call{r.UserID, models.DiscoveredAgentTypeID(r.AgentType)}] = true
		}
	}
	return out, nil
}

// onGateway adds the users whose agent calls the gateway without a verified
// policy that is meant for them, or with a version that the catalog flags. Only a
// call with a verified user counts.
func (s sightings) onGateway(db *gorm.DB, from, to time.Time) error {
	found := map[time.Time][]flaggedCall{}
	var users, without []uint
	for day := from; day.Before(to); day = day.AddDate(0, 0, 1) {
		calls, err := flaggedCalls(db, day)
		if err != nil {
			return err
		}
		found[day] = calls
		for _, c := range calls {
			users = append(users, c.UserID)
			if c.NoPolicy {
				without = append(without, c.UserID)
			}
		}
	}
	slices.Sort(users)
	slices.Sort(without)
	users, without = slices.Compact(users), slices.Compact(without)
	live, err := liveUsers(db, users)
	if err != nil {
		return err
	}
	due, err := duePolicies(db, without, from, to)
	if err != nil {
		return err
	}
	for day := from; day.Before(to); day = day.AddDate(0, 0, 1) {
		for _, c := range found[day] {
			if !live[c.UserID] {
				continue
			}
			on := sighting{Type: models.BypassOldClient, AgentType: models.DiscoveredAgentTypeID(c.AgentType), UserID: c.UserID}
			if c.Flagged {
				s.add(on, day, "")
				for _, v := range c.Versions {
					s.add(on, day, v)
				}
			}
			if p, ok := due[signedIn{c.UserID, on.AgentType}]; ok && c.NoPolicy && !day.Before(p.from) {
				on.Type = models.BypassUnverifiedPolicy
				s.add(on, day, p.packID)
			}
		}
	}
	return nil
}

type signedIn struct {
	user      uint
	agentType string
}

// duePolicy is the pack that a user's calls with an agent have to come with, and
// from when.
type duePolicy struct {
	packID string
	from   time.Time
}

// duePolicies returns the policies that are certainly due. A call does not say
// which sign-in it is of, so each sign-in that the user has with the agent must have
// a published policy (models.AgentPolicies), and only calls after the last one that
// ended since begin count. Neither assignments nor teams have a
// history: a policy counts from when a token of the sign-in was issued with it. For
// one that doesn't depend on a team, it can also count from the last change of the
// assignment and the pack. The client then has as long as in the policy status.
func duePolicies(db *gorm.DB, users []uint, begin, now time.Time) (map[signedIn]duePolicy, error) {
	var signIns []models.PolicyClient
	for some := range slices.Chunk(users, 500) {
		var rows []models.PolicyClient
		if err := db.Where("user_id IN ? AND expires_at >= ?", some, now).Order("family_id").Find(&rows).Error; err != nil {
			return nil, err
		}
		signIns = append(signIns, rows...)
	}
	policies, err := models.AgentPolicies(db, users)
	if err != nil {
		return nil, err
	}
	var packs []models.PolicyPack
	if err := db.Select("id", "current_version", "updated_at").Find(&packs).Error; err != nil {
		return nil, err
	}
	published := map[string]time.Time{} // to everyone, not only the teams of a rollout
	for _, p := range packs {
		if p.CurrentVersion != "" {
			published[p.ID] = p.UpdatedAt
		}
	}
	out, unsure := map[signedIn]duePolicy{}, map[signedIn]bool{}
	for _, c := range signIns {
		k := signedIn{c.UserID, c.AgentType}
		a := policies(c.AgentType, c.ProjectID, c.UserID)
		if a == nil || a.Invalid {
			unsure[k] = true
			continue
		}
		from := c.AssignedAt
		if c.AssignedPackID != a.PackID {
			at, all := published[a.PackID]
			if a.GroupID != nil || !all {
				unsure[k] = true
				continue
			}
			if from = a.UpdatedAt; at.After(from) {
				from = at
			}
		}
		from = from.Add(models.PolicyFetchDeadline(time.Duration(c.TokenTTLSeconds) * time.Second))
		if p, ok := out[k]; !ok || from.After(p.from) {
			out[k] = duePolicy{a.PackID, from}
		}
	}
	for k := range unsure {
		delete(out, k)
	}
	ended, err := endedSignIns(db, users, signIns, begin)
	if err != nil {
		return nil, err
	}
	for k, at := range ended {
		if p, ok := out[k]; ok && at.After(p.from) {
			out[k] = duePolicy{p.packID, at}
		}
	}
	return out, nil
}

// endedSignIns returns when the users last ended a sign-in with an agent, by
// signing out or letting it expire, since begin. The refresh tokens of those stay.
func endedSignIns(db *gorm.DB, users []uint, live []models.PolicyClient, begin time.Time) (map[signedIn]time.Time, error) {
	// The times are in local time, and SQLite compares text. One from before begin
	// changes nothing.
	begin = begin.AddDate(0, 0, -1)
	lives := map[string]bool{}
	for _, c := range live {
		lives[c.FamilyID] = true
	}
	out := map[signedIn]time.Time{}
	for some := range slices.Chunk(users, 500) {
		var tokens []models.RefreshToken
		if err := db.Select("family_id", "user_id", "agent_type", "expires_at", "revoked_at").
			Where("user_id IN ? AND agent_type <> ''", some).
			Where("(revoked_at IS NULL AND expires_at >= ?) OR revoked_at >= ?", begin, begin).Find(&tokens).Error; err != nil {
			return nil, err
		}
		for _, t := range tokens {
			at := t.ExpiresAt
			if t.RevokedAt != nil {
				at = *t.RevokedAt
			}
			if k := (signedIn{t.UserID, t.AgentType}); !lives[t.FamilyID] && at.After(out[k]) {
				out[k] = at
			}
		}
	}
	return out, nil
}

// flaggedCall is what was wrong with the calls of a user with an agent type on a
// day.
type flaggedCall struct {
	UserID            uint
	AgentType         string
	Versions          []string // that were flagged, at most maxVersions
	Flagged, NoPolicy bool
}

// maxVersions is how many versions are kept of a flaggedCall: the client says
// which it has.
const maxVersions = 20

// flaggedCalls reads the chat records of a day. A call with an App's key or an
// outside token can't have a verified policy, so only a coding agent's sign-in,
// whose token names the agent type, can be without one.
func flaggedCalls(db *gorm.DB, day time.Time) ([]flaggedCall, error) {
	noPolicy := "agent_type_source = '" + string(authidentity.AgentTypeToken) + "' AND COALESCE(managed_policy_verification, '') <> '" + string(authidentity.VerificationVerified) + "'"
	flagged := "COALESCE(agent_version_flag, '') <> ''"
	version := "CASE WHEN " + flagged + " THEN COALESCE(agent_type_version, '') ELSE '' END"
	rows, err := db.Model(&models.LLMChatRecord{}).
		Select("identity_user_id AS user_id, agent_type_id AS agent_type, "+version+" AS version, "+
			"MAX(CASE WHEN "+flagged+" THEN 1 ELSE 0 END) AS flagged, MAX(CASE WHEN "+noPolicy+" THEN 1 ELSE 0 END) AS no_policy").
		Where(models.TimeRange(db, "time_stamp", day, day.AddDate(0, 0, 1))).
		Where("identity_user_id IS NOT NULL AND subject_verification = ? AND agent_type_id <> ''", string(authidentity.VerificationVerified)).
		Where("(" + flagged + ") OR (" + noPolicy + ")").
		Group("identity_user_id, agent_type_id, " + version).Order("user_id, agent_type, version").Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// One by one, and every row counts, also one whose version isn't kept.
	var out []flaggedCall
	for rows.Next() {
		var user uint
		var agentType, v string
		var isFlagged, isWithout int
		if err := rows.Scan(&user, &agentType, &v, &isFlagged, &isWithout); err != nil {
			return nil, err
		}
		if n := len(out); n == 0 || out[n-1].UserID != user || out[n-1].AgentType != agentType {
			out = append(out, flaggedCall{UserID: user, AgentType: agentType})
		}
		c := &out[len(out)-1]
		c.Flagged, c.NoPolicy = c.Flagged || isFlagged != 0, c.NoPolicy || isWithout != 0
		if v != "" && len(c.Versions) < maxVersions {
			c.Versions = append(c.Versions, v)
		}
	}
	return out, rows.Err()
}

func liveUsers(db *gorm.DB, users []uint) (map[uint]bool, error) {
	live := map[uint]bool{}
	for some := range slices.Chunk(users, 500) {
		var ids []uint
		if err := db.Model(&models.User{}).Where("id IN ?", some).Pluck("id", &ids).Error; err != nil {
			return nil, err
		}
		for _, id := range ids {
			live[id] = true
		}
	}
	return live, nil
}
