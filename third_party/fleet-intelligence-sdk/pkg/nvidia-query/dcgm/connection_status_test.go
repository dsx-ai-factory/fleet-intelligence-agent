// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// connection_status_test.go verifies the native session availability contract.
package dcgm

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// statusFixedInstance provides the fixed-instance availability contract without
// accessing native DCGM state.
type statusFixedInstance struct {
	Instance
	exists bool
}

func (i *statusFixedInstance) DCGMExists() bool { return i.exists }

// statusManagedInstance reports a retained failure independently of whether a
// previous native owner was initialized.
type statusManagedInstance struct {
	Instance
	err error
}

func (i *statusManagedInstance) ConnectionError() error { return i.err }

// TestConnectionErrorUsesManagedFailure distinguishes an unavailable dependency
// from an initialized owner's cached presence flag.
func TestConnectionErrorUsesManagedFailure(t *testing.T) {
	outage := errors.Join(ErrDCGMUnavailable, errors.New("Host engine connection invalid/disconnected"))
	for _, test := range []struct {
		name string
		inst Instance
		want error
	}{
		{name: "nil", want: ErrDCGMUnavailable},
		{name: "fixed unavailable", inst: NewNoOp(), want: ErrDCGMUnavailable},
		{name: "fixed initialized", inst: &statusFixedInstance{exists: true}},
		{name: "managed failed owner", inst: &statusManagedInstance{
			Instance: &statusFixedInstance{exists: true}, err: outage,
		}, want: outage},
		{name: "managed recovered owner", inst: &statusManagedInstance{Instance: NewNoOp()}},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ConnectionError(test.inst)
			if test.want != nil {
				require.ErrorIs(t, err, test.want)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
