// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"

	"github.com/petenewcomb/streampool/internal/canceltree"
	"github.com/petenewcomb/streampool/internal/execpool"
)

// waitDone returns the channel on which a goroutine that is about to park waits
// for ctx's cancellation. It is the channel of ctx's meta, so that waiting
// goroutines do not all select on the user's channel ([canceltree]), or
// ctx.Done() if ctx has no meta or a user derived it with a cancellation of its
// own. When it closes, ctx.Err() is not nil.
func waitDone(ctx context.Context) <-chan struct{} {
	return waitCanceler(ctx).Done()
}

// waitCanceler is waitDone for a callee that may turn out not to park: the
// meta joins the tree only when Done is called.
func waitCanceler(ctx context.Context) execpool.Canceler {
	if m, ok := metaFromContext(ctx); ok && m.selfCtx != nil && (m.selfCtx == ctx || m.selfCtx.Done() == ctx.Done()) {
		return (*metaCanceler)(m)
	}
	return ctx
}

// causeOf returns ctx's cause in place of its Err, and any other err as it is: a
// submit reports a cancellation with its cause, as [WithPool] does.
func causeOf(ctx context.Context, err error) error {
	if err != nil && err == ctx.Err() { //nolint:errorlint // only the bare error is replaced
		return context.Cause(ctx)
	}
	return err
}

// waitCtx returns a context that ends with the pool's cancellation, for a wait
// under ctx: ctx itself if it has the pool's Done channel, so that the wait gets
// a channel of its own.
func (ps *poolScope) waitCtx(ctx context.Context) context.Context {
	if m, ok := metaFromContext(ctx); ok && m.selfCtx == ctx {
		if metaCtxPool.SourceDone(ctx) == metaCtxPool.SourceDone(ps.ctx) {
			return ctx
		}
	}
	return ps.ctx
}

type metaCanceler ctxMeta

func (mc *metaCanceler) Done() <-chan struct{} { return (*ctxMeta)(mc).joinCancel() }
func (mc *metaCanceler) Err() error            { return mc.selfCtx.Err() }

// joinCancel puts cm in the tree of its context's Done channel, if it is not
// there yet, and returns its channel. cm goes under its parent if that has the
// same Done channel; the parent stays as long as cm, which holds a reference on
// it.
func (cm *ctxMeta) joinCancel() <-chan struct{} {
	if ch := cm.cancelNode.Joined(); ch != nil {
		return ch
	}
	done := metaCtxPool.SourceDone(cm.selfCtx)
	p := cm.parent
	if cm.poolMeta != nil {
		p = cm.poolMeta
	}
	if p != nil && p.selfCtx != nil && metaCtxPool.SourceDone(p.selfCtx) == done {
		ch := p.joinCancel()
		if p.cancelNode.Joined() == nil {
			return ch // is closed
		}
		return cm.cancelNode.JoinNode(&p.cancelNode)
	}
	if s := canceltree.Of(metaCtxPool.Source(cm.selfCtx)); s != nil {
		return cm.cancelNode.JoinSource(s)
	}
	if done != nil {
		return done // is closed
	}
	return cm.cancelNode.JoinNothing()
}
