// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"fmt"

	// Superfluous alias needed to work around
	// https://github.com/golang/go/issues/12794
	"github.com/petenewcomb/streampool"
)

// Tasks that run at the same time. Run returns when all of them are done.
func Example() {
	ctx := context.Background()

	greet := streampool.NewFnLauncher(func(ctx context.Context, name string, _ error) error {
		fmt.Println("Hello,", name)
		return nil
	})
	err := streampool.Run(ctx, func(ctx context.Context) error {
		for _, name := range []string{"Ana", "Bo", "Cy"} {
			if err := greet.Submit(ctx, name); err != nil {
				return err
			}
		}
		return nil
	})
	fmt.Println(err)

	// Unordered output:
	// Hello, Ana
	// Hello, Bo
	// Hello, Cy
	// <nil>
}

// Tasks that return values: each submits its result to a skimmer, whose handler
// gets one result at a time.
func Example_results() {
	ctx := context.Background()

	total := 0
	add := streampool.NewFnSkimmer(func(_ context.Context, n int, err error) error {
		total += n // one result at a time: no lock needed
		return err
	})
	square := streampool.NewFnLauncher(func(ctx context.Context, n int, _ error) error {
		return add.Submit(ctx, n*n)
	})
	err := streampool.Run(ctx, func(ctx context.Context) error {
		for n := range 10 {
			if err := square.Submit(ctx, n); err != nil {
				return err
			}
		}
		return nil
	})
	fmt.Println(total, err)
	// Output: 285 <nil>
}
