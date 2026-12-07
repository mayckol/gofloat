package database

import "context"

// TxManager runs several repository calls in one transaction. Services own transactions; handlers
// never open one.
type TxManager interface {
	// WithTx runs fn in a transaction carried by the ctx it passes to fn. The transaction commits
	// when fn returns nil, and rolls back when fn returns an error, which WithTx returns unchanged,
	// or panics. A WithTx inside fn joins the outer transaction.
	WithTx(ctx context.Context, fn func(ctx context.Context) error) error
}
