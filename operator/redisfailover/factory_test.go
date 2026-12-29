package redisfailover

import (
	"errors"
	"testing"
	"time"

	"github.com/spotahome/kooper/v2/controller/leaderelection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"

	redisfailoverv1 "github.com/spotahome/redis-operator/api/redisfailover/v1"
	mockk8s "github.com/spotahome/redis-operator/mocks/service/k8s"
)

func TestRedisFailoverWatchPreservesBookmarksAndErrors(t *testing.T) {
	source := watch.NewRaceFreeFake()
	client := mockk8s.NewServices(t)
	opts := metav1.ListOptions{
		AllowWatchBookmarks:  true,
		SendInitialEvents:    new(true),
		ResourceVersionMatch: metav1.ResourceVersionMatchNotOlderThan,
	}
	client.EXPECT().WatchRedisFailovers(mock.Anything, "", opts).Return(source, nil)
	retriever := NewRedisFailoverRetriever(Config{SupportedNamespacesRegex: "^selected$"}, client, "")
	stream, err := retriever.Watch(t.Context(), opts)
	require.NoError(t, err)

	selected := &redisfailoverv1.RedisFailover{ObjectMeta: metav1.ObjectMeta{Namespace: "selected"}}
	excluded := &redisfailoverv1.RedisFailover{ObjectMeta: metav1.ObjectMeta{Namespace: "other"}}
	bookmark := &redisfailoverv1.RedisFailover{ObjectMeta: metav1.ObjectMeta{
		ResourceVersion: "42",
		Annotations:     map[string]string{metav1.InitialEventsAnnotationKey: "true"},
	}}
	expired := &metav1.Status{Status: metav1.StatusFailure, Reason: metav1.StatusReasonExpired}
	source.Add(selected)
	source.Add(excluded)
	source.Action(watch.Bookmark, bookmark)
	source.Modify(excluded)
	source.Modify(selected)
	source.Delete(excluded)
	source.Delete(selected)
	source.Error(expired)
	source.Stop()

	var got []watch.Event
	for event := range stream.ResultChan() {
		got = append(got, event)
	}
	assert.Equal(t, []watch.Event{
		{Type: watch.Added, Object: selected},
		{Type: watch.Bookmark, Object: bookmark},
		{Type: watch.Modified, Object: selected},
		{Type: watch.Deleted, Object: selected},
		{Type: watch.Error, Object: expired},
	}, got)
}

func TestRedisFailoverWatchReturnsStartError(t *testing.T) {
	client := mockk8s.NewServices(t)
	want := errors.New("watch failed")
	client.EXPECT().WatchRedisFailovers(mock.Anything, "selected", metav1.ListOptions{}).Return(nil, want)
	retriever := NewRedisFailoverRetriever(Config{}, client, "selected")

	stream, err := retriever.Watch(t.Context(), metav1.ListOptions{})
	require.ErrorIs(t, err, want)
	assert.Nil(t, stream)
}

func TestLeaderElectionLockConfig(t *testing.T) {
	tests := []struct {
		name   string
		cfg    Config
		expCfg *leaderelection.LockConfig
		expErr bool
	}{
		{
			name: "Zero or negative values fall back to defaults",
			cfg: Config{
				LeaderElectionLeaseDuration: -1 * time.Second,
			},
			expCfg: &leaderelection.LockConfig{
				LeaseDuration: DefaultLeaderElectionLeaseDuration,
				RenewDeadline: DefaultLeaderElectionRenewDeadline,
				RetryPeriod:   DefaultLeaderElectionRetryPeriod,
			},
		},
		{
			name: "Valid values pass through unchanged",
			cfg: Config{
				LeaderElectionLeaseDuration: 30 * time.Second,
				LeaderElectionRenewDeadline: 20 * time.Second,
				LeaderElectionRetryPeriod:   5 * time.Second,
			},
			expCfg: &leaderelection.LockConfig{
				LeaseDuration: 30 * time.Second,
				RenewDeadline: 20 * time.Second,
				RetryPeriod:   5 * time.Second,
			},
		},
		{
			name: "Lease duration not greater than renew deadline errors",
			cfg: Config{
				LeaderElectionLeaseDuration: 40 * time.Second,
				LeaderElectionRenewDeadline: 40 * time.Second,
				LeaderElectionRetryPeriod:   10 * time.Second,
			},
			expErr: true,
		},
		{
			name: "Renew deadline not greater than retry period errors",
			cfg: Config{
				LeaderElectionLeaseDuration: 60 * time.Second,
				LeaderElectionRenewDeadline: 10 * time.Second,
				LeaderElectionRetryPeriod:   10 * time.Second,
			},
			expErr: true,
		},
		{
			name: "Renew deadline within the retry period jitter factor errors",
			cfg: Config{
				LeaderElectionLeaseDuration: 60 * time.Second,
				LeaderElectionRenewDeadline: 11 * time.Second,
				LeaderElectionRetryPeriod:   10 * time.Second,
			},
			expErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert := assert.New(t)

			lockCfg, err := leaderElectionLockConfig(test.cfg)

			if test.expErr {
				assert.Error(err)
			} else {
				assert.NoError(err)
				assert.Equal(test.expCfg, lockCfg)
			}
		})
	}
}
