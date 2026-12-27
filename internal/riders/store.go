package riders

import (
	"context"
	"errors"
	"math"
	"strconv"

	"github.com/redis/go-redis/v9"
)

// Store maintains positions and expiring presence keys in Redis.
type Store struct {
	client *redis.Client
	prefix string
}

// NewStore uses the supplied Redis client without taking ownership of it.
func NewStore(client *redis.Client) *Store { return &Store{client: client} }

// Candidate pairs an online rider with its distance from the search point.
type Candidate struct {
	RiderID    string
	DistanceKM float64
}

func validPoint(lat, lng float64) bool {
	return math.Abs(lat) <= 85.05112878 && math.Abs(lng) <= 180
}

var update = redis.NewScript(`
local now = redis.call('TIME')
redis.call('GEOADD', KEYS[1], ARGV[3], ARGV[2], ARGV[1])
redis.call('HSET', KEYS[2], 'lat', ARGV[2], 'lng', ARGV[3],
           'last_seen_ms', now[1]*1000 + math.floor(now[2]/1000))
redis.call('EXPIRE', KEYS[2], 86400)
redis.call('SET', KEYS[3], '1', 'EX', 60)
return redis.call('PUBLISH', KEYS[4], 'changed')
`)

// Update atomically updates coordinates, refreshes presence and signals tracking subscribers.
func (s *Store) Update(ctx context.Context, riderID string, lat, lng float64) error {
	if riderID == "" || !validPoint(lat, lng) {
		return errors.New("invalid rider location")
	}
	base := s.prefix + "rider:" + riderID
	keys := []string{s.prefix + "geo:riders", base + ":location", base + ":online", base + ":track"}
	return update.Run(ctx, s.client, keys, riderID, lat, lng).Err()
}

// Search without COUNT so expired riders cannot crowd out online ones.
// Redis serializes this check and removal with every location update.
var nearby = redis.NewScript(`
local hits = redis.call('GEOSEARCH', KEYS[1], 'FROMLONLAT', ARGV[1], ARGV[2],
                        'BYRADIUS', ARGV[3], 'km', 'ASC', 'WITHDIST')
local result = {}
for _, hit in ipairs(hits) do
    if redis.call('EXISTS', ARGV[4] .. hit[1] .. ':online') == 1 then
        table.insert(result, hit[1])
        table.insert(result, hit[2])
    else
        redis.call('ZREM', KEYS[1], hit[1])
    end
end
return result
`)

// Nearby returns fresh riders nearest first and removes stale index entries.
func (s *Store) Nearby(ctx context.Context, lat, lng, radiusKM float64) ([]Candidate, error) {
	if !validPoint(lat, lng) || !(radiusKM > 0) || math.IsInf(radiusKM, 1) {
		return nil, errors.New("invalid location search")
	}
	rows, err := nearby.Run(ctx, s.client, []string{s.prefix + "geo:riders"}, lng, lat, radiusKM, s.prefix+"rider:").StringSlice()
	if err != nil {
		return nil, err
	}
	result := make([]Candidate, 0, len(rows)/2)
	for i := 0; i < len(rows); i += 2 {
		d, err := strconv.ParseFloat(rows[i+1], 64)
		if err != nil {
			return nil, err
		}
		result = append(result, Candidate{RiderID: rows[i], DistanceKM: d})
	}
	return result, nil
}

// Online reports whether the most recent presence lease is still valid.
func (s *Store) Online(ctx context.Context, id string) (bool, error) {
	n, err := s.client.Exists(ctx, s.prefix+"rider:"+id+":online").Result()
	return n == 1, err
}
