package controller

import (
	"errors"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

func TestSchedule(t *testing.T) {
	if after, err := schedule(30*time.Second, nil); after != 30*time.Second || err != nil {
		t.Fatal("lost periodic sweep")
	}
	for _, cause := range []error{errChanged, apierrors.NewConflict(claimGV.WithResource("vipreservationclaims").GroupResource(), "name", nil)} {
		if after, err := schedule(0, cause); after != time.Second || err != nil {
			t.Fatal("conflict did not requeue")
		}
	}
	for _, cause := range []error{errSync, errors.New("private content"), apierrors.NewUnauthorized("private content")} {
		if after, err := schedule(time.Second, cause); after != 0 || err == nil || err.Error() == cause.Error() {
			t.Fatal("expected sanitized backoff")
		}
	}
}
