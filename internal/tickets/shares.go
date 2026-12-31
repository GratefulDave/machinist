package tickets

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/owainlewis/machinist/internal/prices"
	"github.com/owainlewis/machinist/internal/protocol"
)

var claudeModel = regexp.MustCompile(`^claude-(opus|sonnet|haiku)-[\d-]+$`)

// claudeVersions says which version a Claude alias such as "opus" ran, when
// the steps recorded exactly one version of it.
func (s *Store) claudeVersions(ctx context.Context) (map[string]string, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT DISTINCT agents FROM run_stages WHERE agents LIKE '%claude-%'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[string][]string{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var agents []protocol.Agent
		_ = json.Unmarshal([]byte(raw), &agents)
		for _, agent := range agents {
			match := claudeModel.FindStringSubmatch(agent.Model)
			if match != nil && !slices.Contains(found[match[1]], agent.Model) {
				found[match[1]] = append(found[match[1]], agent.Model)
			}
		}
	}
	versions := map[string]string{}
	for alias, models := range found {
		if len(models) == 1 {
			versions[alias] = models[0]
		}
	}
	return versions, rows.Err()
}

// stageShare is one agent's part of a step.
type stageShare struct {
	tokens          int64
	cost, estimated float64
	// owns says the step's estimate is partly this agent's, and reports that
	// its reported cost is.
	owns, reports bool
}

// shareStage divides a step between its agents. The estimate and its tokens go
// to the agents whose models the split names, by what each model's tokens cost;
// the reported cost and the other tokens go to the rest. Where one side has no
// agent, the other takes both. The parts add up to the step.
func shareStage(agents []modelKey, split []protocol.TokenUse, tokens int64, cost, estimated float64, list prices.List) []stageShare {
	shares := make([]stageShare, len(agents))
	bare := func(model string) string {
		model = prices.Name(model)
		return strings.ToLower(model[strings.LastIndex(model, "/")+1:])
	}
	weight, counted := make([]float64, len(agents)), make([]int64, len(agents))
	var owners []int
	for _, use := range split {
		var matched []int
		for i, agent := range agents {
			if bare(agent.model) == bare(use.Model) {
				matched = append(matched, i)
			}
		}
		// Unnamed, a Gemini model is Antigravity's and another is taken to be
		// an agent's that recorded none.
		if len(matched) == 0 {
			gemini := strings.HasPrefix(bare(use.Model), "gemini-")
			for i, agent := range agents {
				if gemini && agent.harness == "agy" || !gemini && agent.model == "" && agent.harness != "agy" {
					matched = append(matched, i)
				}
			}
		}
		if len(matched) == 0 {
			for i, agent := range agents {
				if agent.harness == "agy" {
					matched = append(matched, i)
				}
			}
		}
		price, _ := list.Find(use.Model)
		for _, i := range matched {
			if !shares[i].owns {
				shares[i].owns, owners = true, append(owners, i)
			}
			weight[i] += price.Cost(use) / float64(len(matched))
			counted[i] += (use.Input + use.CacheRead + use.CacheWrite + use.Output) / int64(len(matched))
		}
	}
	var others []int
	for i := range agents {
		if !shares[i].owns {
			others = append(others, i)
		}
	}
	if len(owners) == 0 {
		// No split to go by: everyone takes an equal part.
		owners = others
		for _, i := range owners {
			shares[i].owns = true
		}
	}
	if len(others) == 0 {
		others = owners
	}
	for _, i := range others {
		shares[i].reports = true
		shares[i].cost = cost / float64(len(others))
	}

	total, split64 := 0.0, int64(0)
	for _, i := range owners {
		total += weight[i]
		split64 += counted[i]
	}
	for _, i := range owners {
		if total > 0 {
			shares[i].estimated = estimated * weight[i] / total
		} else {
			shares[i].estimated = estimated / float64(len(owners))
		}
	}
	// A split that does not fit the stored total is not used for tokens.
	rest, takers := tokens, others
	if split64 > 0 && split64 <= tokens {
		for _, i := range owners {
			shares[i].tokens = counted[i]
		}
		rest -= split64
	} else {
		takers = make([]int, len(agents))
		for i := range takers {
			takers[i] = i
		}
	}
	for n, i := range takers {
		shares[i].tokens += rest / int64(len(takers))
		if n == 0 {
			shares[i].tokens += rest % int64(len(takers))
		}
	}
	return shares
}
