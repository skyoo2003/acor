// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

type redisStorage struct {
	client redis.UniversalClient
}

// newRedisStorage returns a kvStorage backed by the given Redis client.
func newRedisStorage(client redis.UniversalClient) kvStorage {
	return &redisStorage{client: client}
}

func (s *redisStorage) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	return s.client.HGetAll(ctx, key).Result()
}

func (s *redisStorage) HSet(ctx context.Context, key string, values ...interface{}) error {
	return s.client.HSet(ctx, key, values...).Err()
}

func (s *redisStorage) SAdd(ctx context.Context, key string, members ...interface{}) error {
	return s.client.SAdd(ctx, key, members...).Err()
}

func (s *redisStorage) SMembers(ctx context.Context, key string) ([]string, error) {
	return s.client.SMembers(ctx, key).Result()
}

func (s *redisStorage) SRem(ctx context.Context, key string, members ...interface{}) error {
	return s.client.SRem(ctx, key, members...).Err()
}

func (s *redisStorage) SCard(ctx context.Context, key string) (int64, error) {
	return s.client.SCard(ctx, key).Result()
}

func (s *redisStorage) SIsMember(ctx context.Context, key, member string) (bool, error) {
	return s.client.SIsMember(ctx, key, member).Result()
}

func (s *redisStorage) ZAdd(ctx context.Context, key string, members ...*zMember) error {
	zMembers := make([]redis.Z, len(members))
	for i, m := range members {
		zMembers[i] = redis.Z{Score: m.Score, Member: m.Member}
	}
	return s.client.ZAdd(ctx, key, zMembers...).Err()
}

func (s *redisStorage) ZRange(ctx context.Context, key string, start, stop int64) ([]string, error) {
	return s.client.ZRange(ctx, key, start, stop).Result()
}

func (s *redisStorage) ZRank(ctx context.Context, key, member string) (int64, error) {
	return s.client.ZRank(ctx, key, member).Result()
}

func (s *redisStorage) ZScore(ctx context.Context, key, member string) (float64, error) {
	return s.client.ZScore(ctx, key, member).Result()
}

func (s *redisStorage) ZCard(ctx context.Context, key string) (int64, error) {
	return s.client.ZCard(ctx, key).Result()
}

func (s *redisStorage) ZRem(ctx context.Context, key string, members ...interface{}) error {
	return s.client.ZRem(ctx, key, members...).Err()
}

func (s *redisStorage) Del(ctx context.Context, keys ...string) error {
	return s.client.Del(ctx, keys...).Err()
}

func (s *redisStorage) Exists(ctx context.Context, keys ...string) (int64, error) {
	return s.client.Exists(ctx, keys...).Result()
}

func (s *redisStorage) TxPipelined(ctx context.Context, fn func(pipeliner) error) error {
	_, err := s.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		return fn(&redisPipeliner{pipe: pipe})
	})
	return err
}

func (s *redisStorage) Publish(ctx context.Context, channel string, message interface{}) error {
	return s.client.Publish(ctx, channel, message).Err()
}

func (s *redisStorage) Subscribe(ctx context.Context, channels ...string) subscription {
	return &redisSubscription{pubsub: s.client.Subscribe(ctx, channels...), done: make(chan struct{})}
}

func (s *redisStorage) Close() error {
	return s.client.Close()
}

type redisSubscription struct {
	pubsub    *redis.PubSub
	ch        chan pubSubMessage
	once      sync.Once
	done      chan struct{}
	closeOnce sync.Once
}

// subscribeTimeout bounds the wait for a subscription to be confirmed, which
// otherwise lasts as long as an unresponsive connection stays open.
const subscribeTimeout = 5 * time.Second

func (s *redisSubscription) Receive(ctx context.Context) error {
	_, err := s.pubsub.ReceiveTimeout(ctx, subscribeTimeout)
	return err
}

const pubsubChannelSize = 100

func (s *redisSubscription) Channel() <-chan pubSubMessage {
	s.once.Do(func() {
		ch := make(chan pubSubMessage, pubsubChannelSize)
		src := s.pubsub.ChannelWithSubscriptions()
		go func() {
			defer close(ch)
			for {
				select {
				case <-s.done:
					return
				case event, ok := <-src:
					if !ok {
						return
					}
					// Receive consumed the first confirmation, so another one means the
					// connection was replaced and messages may be missing. The empty
					// message it becomes counts as a peer's invalidation.
					var out pubSubMessage
					if msg, isMessage := event.(*redis.Message); isMessage {
						out = pubSubMessage{Channel: msg.Channel, Payload: msg.Payload}
					}
					select {
					case ch <- out:
					case <-s.done:
						return
					}
				}
			}
		}()
		s.ch = ch
	})
	return s.ch
}

func (s *redisSubscription) Close() error {
	err := s.pubsub.Close()
	s.closeOnce.Do(func() {
		if s.done != nil {
			close(s.done)
		}
	})
	return err
}

type redisPipeliner struct {
	pipe redis.Pipeliner
}

func (p *redisPipeliner) SAdd(ctx context.Context, key string, members ...interface{}) error {
	return p.pipe.SAdd(ctx, key, members...).Err()
}

func (p *redisPipeliner) HSet(ctx context.Context, key string, values ...interface{}) error {
	return p.pipe.HSet(ctx, key, values...).Err()
}

func (p *redisPipeliner) ZAdd(ctx context.Context, key string, members ...*zMember) error {
	zMembers := make([]redis.Z, len(members))
	for i, m := range members {
		zMembers[i] = redis.Z{Score: m.Score, Member: m.Member}
	}
	return p.pipe.ZAdd(ctx, key, zMembers...).Err()
}

func (p *redisPipeliner) Del(ctx context.Context, keys ...string) error {
	return p.pipe.Del(ctx, keys...).Err()
}

func (s *redisStorage) HGet(ctx context.Context, key, field string) (string, error) {
	return s.client.HGet(ctx, key, field).Result()
}

func (s *redisStorage) HMGet(ctx context.Context, key string, fields ...string) (map[string]string, error) {
	values, err := s.client.HMGet(ctx, key, fields...).Result()
	if err != nil {
		return nil, err
	}
	result := make(map[string]string, len(fields))
	for i, value := range values {
		if text, ok := value.(string); ok {
			result[fields[i]] = text
		}
	}
	return result, nil
}
