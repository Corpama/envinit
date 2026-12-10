package checker

import (
	"bytes"
	"strings"
	"testing"

	"envinit/internal/spec"
)

// The env_init policy-routing case: a rule selects this slot's table, and the
// table carries the default route with the next hop.
func TestRDMARouteFactsFromPolicyRouting(t *testing.T) {
	output := strings.Join([]string{
		"0:	from all lookup main",
		"32761:	from 25.16.1.2 lookup 101",
		"32762:	from all oif xgbe1 lookup 101",
		"--RULES--",
		"default via 25.16.1.1 dev xgbe1 table 101",
		"25.16.1.0/28 dev xgbe1 scope link src 25.16.1.2 table 101",
		"default via 10.208.14.1 dev xgbe0 proto static",
		"--ROUTES--",
	}, "\n")

	facts := parseRDMARouteDiscovery(output)
	route, ok := rdmaRouteFactFor(facts, "xgbe1")
	if !ok {
		t.Fatalf("expected a route fact for xgbe1, got %#v", facts)
	}
	if route.Gateway != "25.16.1.1" {
		t.Fatalf("expected the policy-routing gateway 25.16.1.1, got %q", route.Gateway)
	}
	if route.Table != "101" {
		t.Fatalf("expected table 101 from the rule, got %q", route.Table)
	}
	if route.Source != "policy-rule" {
		t.Fatalf("expected the policy-rule source, got %q", route.Source)
	}
}

// The table must come from the rule, never from a hardcoded 101+idx.
func TestRDMARouteFactsUsesRuleTableNotSlotIndex(t *testing.T) {
	output := strings.Join([]string{
		"32761:	from 25.16.1.2 lookup 250",
		"--RULES--",
		"default via 25.16.1.1 dev xgbe1 table 250",
		"--ROUTES--",
	}, "\n")

	route, ok := rdmaRouteFactFor(parseRDMARouteDiscovery(output), "xgbe1")
	if !ok {
		t.Fatal("expected a route fact for xgbe1")
	}
	if route.Table != "250" {
		t.Fatalf("expected the observed table 250, got %q", route.Table)
	}
	if route.Gateway != "25.16.1.1" {
		t.Fatalf("expected gateway 25.16.1.1, got %q", route.Gateway)
	}
}

// Both rule spellings and both selector forms must be recognised.
func TestRDMARouteFactsAcceptsRuleVariants(t *testing.T) {
	for _, rule := range []string{
		"32761:	from 25.16.1.2 lookup 101",
		"32761:	from 25.16.1.2/32 lookup 101",
		"32761:	from 25.16.1.2 table 101",
		"32761:	from all oif xgbe1 lookup 101",
	} {
		output := strings.Join([]string{
			rule,
			"--RULES--",
			"default via 25.16.1.1 dev xgbe1 table 101",
			"--ROUTES--",
		}, "\n")
		route, ok := rdmaRouteFactFor(parseRDMARouteDiscovery(output), "xgbe1")
		if !ok || route.Gateway != "25.16.1.1" || route.Table != "101" {
			t.Fatalf("rule %q: expected gateway 25.16.1.1 in table 101, got %#v (ok=%v)", rule, route, ok)
		}
	}
}

// A machine configured without policy routing: no rules at all, but the main
// table routes this slot's subnet through a next hop on this interface.
func TestRDMARouteFactsFromMainTableSubnetRoute(t *testing.T) {
	output := strings.Join([]string{
		"0:	from all lookup main",
		"--RULES--",
		"default via 10.208.14.1 dev xgbe0 proto static",
		"25.16.1.0/28 via 25.16.1.1 dev xgbe1",
		"10.208.14.0/26 dev xgbe0 scope link src 10.208.14.100",
		"--ROUTES--",
	}, "\n")

	route, ok := rdmaRouteFactFor(parseRDMARouteDiscovery(output), "xgbe1")
	if !ok {
		t.Fatal("expected a route fact for xgbe1")
	}
	if route.Gateway != "25.16.1.1" {
		t.Fatalf("expected the subnet-route gateway 25.16.1.1, got %q", route.Gateway)
	}
	if route.Table != "" {
		t.Fatalf("no policy routing means no observed table, got %q", route.Table)
	}
}

// The main-table default route may only be used when it actually leaves
// through this slot's interface.
func TestRDMARouteFactsUsesMainDefaultRouteOnlyForItsOwnDevice(t *testing.T) {
	output := strings.Join([]string{
		"0:	from all lookup main",
		"--RULES--",
		"default via 10.208.14.1 dev xgbe0 proto static",
		"--ROUTES--",
	}, "\n")
	facts := parseRDMARouteDiscovery(output)

	// The management interface's default route must not leak into an RDMA slot.
	if route, ok := rdmaRouteFactFor(facts, "xgbe1"); ok && strings.TrimSpace(route.Gateway) != "" {
		t.Fatalf("the management default route must never fill an RDMA slot, got %q", route.Gateway)
	}

	// The same route is a valid fact for the interface that carries it.
	own, ok := rdmaRouteFactFor(facts, "xgbe0")
	if !ok || own.Gateway != "10.208.14.1" {
		t.Fatalf("expected 10.208.14.1 for the interface carrying the default route, got %#v", own)
	}
}

// A policy-routing table whose default route leaves through a different
// interface must not be attributed to this slot.
func TestRDMARouteFactsRejectsWrongDeviceInPolicyTable(t *testing.T) {
	output := strings.Join([]string{
		"32761:	from 25.16.1.2 lookup 101",
		"--RULES--",
		"default via 25.16.1.1 dev xgbe9 table 101",
		"--ROUTES--",
	}, "\n")

	route, _ := rdmaRouteFactFor(parseRDMARouteDiscovery(output), "xgbe1")
	if strings.TrimSpace(route.Gateway) != "" {
		t.Fatalf("a route on another device must not be used, got %q", route.Gateway)
	}
}

// route -n: only a row flagged G is a real next hop. An on-link row shows the
// host's own address in the Gateway column.
func TestRDMARouteFactsFromRouteN(t *testing.T) {
	output := strings.Join([]string{
		"0:	from all lookup main",
		"--RULES--",
		"--ROUTES--",
		"Destination     Gateway         Genmask         Flags Metric Ref    Use Iface",
		"0.0.0.0         25.16.1.1       0.0.0.0         UG    100    0        0 xgbe1",
		"25.16.1.0       25.16.1.2       255.255.255.240 U     100    0        0 xgbe1",
	}, "\n")

	route, ok := rdmaRouteFactFor(parseRDMARouteDiscovery(output), "xgbe1")
	if !ok || route.Gateway != "25.16.1.1" {
		t.Fatalf("expected 25.16.1.1 from the flagged default route, got %#v (ok=%v)", route, ok)
	}

	// With only the on-link row present, nothing may be reported: the host's
	// own address is not a gateway.
	onLink := strings.Join([]string{
		"0:	from all lookup main",
		"--RULES--",
		"--ROUTES--",
		"Destination     Gateway         Genmask         Flags Metric Ref    Use Iface",
		"25.16.1.0       25.16.1.2       255.255.255.240 U     100    0        0 xgbe1",
	}, "\n")
	if route, ok := rdmaRouteFactFor(parseRDMARouteDiscovery(onLink), "xgbe1"); ok && strings.TrimSpace(route.Gateway) != "" {
		t.Fatalf("an on-link row is not a gateway, got %q", route.Gateway)
	}
}

// An observed gateway overwrites the plan and is logged; an unobserved one
// leaves the plan intact.
func TestApplyRDMARouteFactsOverwriteAndPreserve(t *testing.T) {
	t.Run("observed overwrites and logs", func(t *testing.T) {
		target := Target{
			Name: "node1",
			RDMA: []spec.RDMARecord{
				{Name: "xgbe1", IP: "25.16.1.2", Gateway: "25.16.1.99", Table: "101"},
			},
		}
		routes := []discoveredRDMARoute{
			{Iface: "xgbe1", Gateway: "25.16.1.1", Table: "250", Source: "policy-rule"},
		}
		var out bytes.Buffer
		applyRDMARouteFacts(&target, routes, &out)

		if target.RDMA[0].Gateway != "25.16.1.1" {
			t.Fatalf("expected the observed gateway to overwrite, got %q", target.RDMA[0].Gateway)
		}
		if target.RDMA[0].Table != "250" {
			t.Fatalf("expected the observed table to overwrite, got %q", target.RDMA[0].Table)
		}
		if !strings.Contains(out.String(), "25.16.1.99 -> 25.16.1.1") {
			t.Fatalf("expected the old -> new change to be logged, got:\n%s", out.String())
		}
	})

	t.Run("unobserved preserves the plan", func(t *testing.T) {
		target := Target{
			Name: "node1",
			RDMA: []spec.RDMARecord{
				{Name: "xgbe1", IP: "25.16.1.2", Gateway: "25.16.1.99", Table: "101"},
			},
		}
		var out bytes.Buffer
		applyRDMARouteFacts(&target, []discoveredRDMARoute{{Iface: "xgbe1"}}, &out)

		if target.RDMA[0].Gateway != "25.16.1.99" {
			t.Fatalf("an unobserved gateway must not blank the plan, got %q", target.RDMA[0].Gateway)
		}
		if target.RDMA[0].Table != "101" {
			t.Fatalf("an unobserved table must not blank the plan, got %q", target.RDMA[0].Table)
		}
	})

	t.Run("no routes at all preserves the plan", func(t *testing.T) {
		target := Target{
			Name: "node1",
			RDMA: []spec.RDMARecord{
				{Name: "xgbe1", IP: "25.16.1.2", Gateway: "25.16.1.99", Table: "101"},
			},
		}
		var out bytes.Buffer
		applyRDMARouteFacts(&target, nil, &out)

		if target.RDMA[0].Gateway != "25.16.1.99" || target.RDMA[0].Table != "101" {
			t.Fatalf("a failed route probe must leave the plan untouched, got %q/%q", target.RDMA[0].Gateway, target.RDMA[0].Table)
		}
	})
}
