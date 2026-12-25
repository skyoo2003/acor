// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	miniredis "github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"
)

// secureRedis starts a server that accepts only TLS and only the ACL user "acor".
// The certificate is the one net/http/httptest carries for 127.0.0.1.
func secureRedis(t *testing.T) (addr string, client *tls.Config) {
	t.Helper()
	web := httptest.NewTLSServer(nil)
	t.Cleanup(web.Close)
	mr, err := miniredis.RunTLS(&tls.Config{Certificates: web.TLS.Certificates, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mr.Close)
	mr.RequireUserAuth("acor", "secret")
	return mr.Addr(), web.Client().Transport.(*http.Transport).TLSClientConfig
}

func TestTLSAndUsername(t *testing.T) {
	addr, tlsConfig := secureRedis(t)
	for name, args := range map[string]AhoCorasickArgs{
		"standalone": {Addr: addr},
		"preset":     {Addr: addr, Preset: PresetBalanced},
		"cluster":    {Addrs: []string{addr}},
		"ring":       {RingAddrs: map[string]string{"shard-1": addr}},
	} {
		t.Run(name, func(t *testing.T) {
			args.Name, args.Username, args.Password, args.TLSConfig = name, "acor", "secret", tlsConfig
			ac, err := Create(&args)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ac.Close() }()
			if _, err = ac.Add("he"); err != nil {
				t.Fatal(err)
			}
			if got, findErr := ac.Find("he is"); findErr != nil || !slices.Equal(got, []string{"he"}) {
				t.Fatalf("Find = %v, %v", got, findErr)
			}
		})
	}

	t.Run("versioned", func(t *testing.T) {
		v := openV3Integration(t, t.Context(), &VersionedOptions{Redis: AhoCorasickArgs{
			Addr: addr, Name: "v3", Username: "acor", Password: "secret", TLSConfig: tlsConfig,
		}})
		if _, err := v.Add(t.Context(), v.Status().ServingVersion, "he"); err != nil {
			t.Fatal(err)
		}
	})

	for name, args := range map[string]AhoCorasickArgs{
		"no TLS":          {Username: "acor", Password: "secret"},
		"no username":     {Password: "secret", TLSConfig: tlsConfig},
		"untrusted roots": {Username: "acor", Password: "secret", TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}},
	} {
		t.Run(name, func(t *testing.T) {
			args.Addr, args.Name = addr, "rejected"
			if ac, err := Create(&args); err == nil {
				_ = ac.Close()
				t.Fatal("Create succeeded")
			}
		})
	}
}

// miniredis has no sentinel, so this checks the options that reach the client.
func TestSentinelTLSAndUsername(t *testing.T) {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	client, err := newRedisClient(&AhoCorasickArgs{
		Addrs: []string{"127.0.0.1:26379"}, MasterName: "mymaster", Username: "acor", TLSConfig: tlsConfig,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if opt := client.(*redis.Client).Options(); opt.Username != "acor" || opt.TLSConfig == nil {
		t.Fatalf("Username = %q, TLSConfig = %v", opt.Username, opt.TLSConfig)
	}
}
