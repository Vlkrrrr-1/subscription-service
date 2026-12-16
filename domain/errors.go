package domain

import "errors"

var (
	// ErrSubscriptionNotFound is returned by repositories when no
	// subscription exists for the given id.
	ErrSubscriptionNotFound = errors.New("subscription not found")

	// ErrAlreadyCancelled is returned by Cancel when the subscription
	// is already in the CANCELLED state.
	ErrAlreadyCancelled = errors.New("subscription already cancelled")

	// ErrInvalidCustomer is returned when the billing provider reports
	// the customer as not valid for subscribing.
	ErrInvalidCustomer = errors.New("customer is not valid for billing")

	// ErrInvalidPrice is returned when a subscription price is not a
	// positive amount of cents.
	ErrInvalidPrice = errors.New("price must be a positive amount of cents")

	// ErrInvalidArgument is wrapped with details when a required
	// argument is missing or malformed.
	ErrInvalidArgument = errors.New("invalid argument")

	// ErrConcurrentModification is returned when an optimistic-lock
	// check fails: the aggregate was modified by someone else between
	// load and commit.
	ErrConcurrentModification = errors.New("subscription was modified concurrently")
)
