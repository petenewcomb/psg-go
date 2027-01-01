// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/stretchr/testify/assert"
)

// A process that runs several independent pipelines still shares what is
// scarce between them: the connections, the downstream service's
// concurrency. A forest is that shape. Its trees are whole plans, each run
// as its own wave under its own top-level context, concurrently; the forest
// itself has no operations, only limiters, which a tree's limiter draw may
// alias exactly as a subjob's may alias its parent's. A limiter two trees
// alias sees demand from waves that share nothing else.

// ForestConfig controls forests. Prob is the chance a generated plan is a
// forest rather than a single tree; Trees is how many trees it has. Which of
// the forest's limiters a tree aliases is the limiter draw's Inherit.
type ForestConfig struct {
	Prob  float64
	Trees BiasedIntConfig
}

//nolint:mnd // default configuration
var defaultForestConfig = ForestConfig{
	Prob:  0.2,
	Trees: BiasedIntConfig{Min: 2, Med: 2, Max: 4},
}

// Tree is a forest's step: one whole plan, run as its own wave.
type Tree struct {
	Plan *Plan
}

func (tr Tree) Duration() time.Duration { return tr.Plan.MaxPathDuration }

func (tr Tree) Dump(fs fmt.State, indent string) {
	planIndent := indent + "  "
	_, _ = fmt.Fprintf(fs, "tree:\n%s", planIndent)
	tr.Plan.Dump(fs, planIndent)
}

// newForest draws a forest: its limiters, then its trees against them.
func newForest(r *Rand, config *Config, nextIDs *idCounters) *Plan {
	plan := &Plan{ID: nextIDs.Plan, Forest: true, CancelTriggerRunnerID: -1}
	nextIDs.Plan++
	nextIDs.grew()
	drawLimiters(r, config, nextIDs, nil, plan)
	n := config.Forest.Trees.Draw(r)
	for range n {
		plan.Steps = append(plan.Steps, Tree{Plan: newPlan(r, config, nextIDs, plan)})
	}
	return plan
}

// runTrees runs the forest's trees concurrently, each as a fresh wave with
// this controller as its parent, which is what aliases the forest's
// limiters and their trackers into the tree. ctx is the forest's own
// top-level context, so every tree's wave is a top-level wave.
func (c *controller) runTrees(ctx context.Context, t assert.TestingT) {
	chk := assert.New(t)
	var wg sync.WaitGroup
	for _, step := range c.Plan.Steps {
		tree, ok := step.(Tree)
		if !ok {
			chk.Fail(fmt.Sprintf("forest step %T is not a Tree", step))
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := run(ctx, t, tree.Plan, c, nil)
			if classify(err) == dispFail {
				chk.NoError(err)
			}
		}()
	}
	wg.Wait()
}
