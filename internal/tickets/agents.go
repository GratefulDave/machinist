package tickets

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/owainlewis/machinist/internal/prices"
	"github.com/owainlewis/machinist/internal/protocol"
)

// nameAgents fills in what a stored step left out about its agents, from what
// is recorded: an Antigravity agent's model from the step's tokens by kind, and
// an Oh My Pi agent's command and model from its name. A name already there is
// kept, and no price changes.
func (s *Store) nameAgents(ctx context.Context, list prices.List) error {
	rows, err := s.q().QueryContext(ctx, `SELECT run,position,agents,token_split FROM run_stages WHERE agents<>''`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type step struct {
		run      string
		position int
		agents   []protocol.Agent
		split    []protocol.TokenUse
	}
	var steps []step
	// What each Oh My Pi agent recorded in any of its steps.
	commands, models := map[string]string{}, map[string][]string{}
	for rows.Next() {
		var st step
		var agents, split string
		if err := rows.Scan(&st.run, &st.position, &agents, &split); err != nil {
			return err
		}
		if json.Unmarshal([]byte(agents), &st.agents) != nil {
			continue
		}
		_ = json.Unmarshal([]byte(split), &st.split)
		for _, agent := range st.agents {
			if ompName(agent) == "" {
				continue
			}
			if agent.Command != "" {
				commands[agent.Name] = agent.Command
			}
			if agent.Model != "" && !slices.Contains(models[agent.Name], agent.Model) {
				models[agent.Name] = append(models[agent.Name], agent.Model)
			}
		}
		steps = append(steps, st)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, st := range steps {
		changed := false
		for i := range st.agents {
			agent := &st.agents[i]
			switch name := ompName(*agent); {
			case agent.Harness == "agy" && agent.Model == "":
				if model := splitModel(st.split, len(st.agents) == 1, list); model != "" {
					agent.Model, agent.ModelSource, changed = model, protocol.ModelReported, true
				}
			case name != "":
				if agent.Command == "" {
					agent.Command, changed = cmp.Or(commands[agent.Name], name+".sh"), true
				}
				if agent.Model == "" && len(models[agent.Name]) == 1 {
					agent.Model, agent.ModelSource, changed = models[agent.Name][0], protocol.ModelReported, true
				}
			}
		}
		if !changed {
			continue
		}
		named, err := json.Marshal(st.agents)
		if err != nil {
			return err
		}
		if _, err := s.q().ExecContext(ctx, `UPDATE run_stages SET agents=? WHERE run=? AND position=?`, string(named), st.run, st.position); err != nil {
			return err
		}
	}
	return nil
}

// ompName is the Oh My Pi script an agent is named after, such as omp-astra
// for review-omp-astra, or "".
func ompName(agent protocol.Agent) string {
	at := strings.Index("-"+agent.Name, "-omp-")
	if (agent.Harness != "pi" && agent.Harness != "omp") || at < 0 {
		return ""
	}
	return agent.Name[at:]
}

// splitModel is the Gemini model of a step's split that cost the most. The
// split may hold another agent's tokens, so a model of another family is taken
// only when the step had one agent.
func splitModel(split []protocol.TokenUse, alone bool, list prices.List) string {
	gemini, other := "", ""
	var geminiCost, otherCost float64
	for _, use := range split {
		price, _ := list.Find(use.Model)
		cost := price.Cost(use)
		switch {
		case strings.HasPrefix(prices.Name(use.Model), "gemini-"):
			if gemini == "" || cost > geminiCost {
				gemini, geminiCost = use.Model, cost
			}
		case other == "" || cost > otherCost:
			other, otherCost = use.Model, cost
		}
	}
	if gemini == "" && alone {
		return other
	}
	return gemini
}
