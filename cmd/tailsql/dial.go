// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"context"
	"database/sql"
	"net"
	"time"

	"github.com/lib/pq"
)

// dialFunc adapts a context-aware dial function, such as tsnet.Server.Dial,
// to the pq.Dialer and pq.DialerContext interfaces.
type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// Dial implements pq.Dialer.
func (d dialFunc) Dial(network, addr string) (net.Conn, error) {
	return d(context.Background(), network, addr)
}

// DialTimeout implements pq.Dialer.
func (d dialFunc) DialTimeout(network, addr string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d(ctx, network, addr)
}

// DialContext implements pq.DialerContext.
func (d dialFunc) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return d(ctx, network, addr)
}

// openDBVia returns a function suitable for tailsql.Options.OpenDB that opens
// "postgres" sources with connections made by dial, so the database sees the
// identity of the dialing node. Other drivers are opened with sql.Open.
func openDBVia(dial dialFunc) func(driver, connString string) (*sql.DB, error) {
	return func(driver, connString string) (*sql.DB, error) {
		if driver != "postgres" {
			return sql.Open(driver, connString)
		}
		c, err := pq.NewConnector(connString)
		if err != nil {
			return nil, err
		}
		c.Dialer(dial)
		return sql.OpenDB(c), nil
	}
}
