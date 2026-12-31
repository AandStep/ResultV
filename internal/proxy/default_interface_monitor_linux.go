// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

//go:build linux && !android

package proxy

import (
	"net"

	"github.com/sagernet/netlink"
	E "github.com/sagernet/sing/common/exceptions"
	"golang.org/x/sys/unix"
)

func useFilteredDefaultInterfaceMonitor() bool { return true }

func isLinuxDefaultRouteDst(dst *net.IPNet) bool {
	if dst == nil {
		return true
	}
	ones, _ := dst.Mask.Size()
	return ones == 0
}

func listPlatformDefaultRouteCandidates() ([]defaultRouteCandidate, error) {
	linkCache := make(map[int]netlink.Link)
	lookupLink := func(idx int) (netlink.Link, bool) {
		if link, ok := linkCache[idx]; ok {
			return link, link != nil
		}
		link, err := netlink.LinkByIndex(idx)
		if err != nil {
			linkCache[idx] = nil
			return nil, false
		}
		linkCache[idx] = link
		return link, true
	}

	var candidates []defaultRouteCandidate
	err := netlink.RouteListFilteredIter(
		netlink.FAMILY_ALL,
		&netlink.Route{Table: unix.RT_TABLE_MAIN},
		netlink.RT_FILTER_TABLE,
		func(route netlink.Route) bool {
			if !isLinuxDefaultRouteDst(route.Dst) || route.Type != unix.RTN_UNICAST {
				return true
			}
			var metric uint32
			if route.Priority > 0 {
				metric = uint32(route.Priority)
			}
			isIPv6 := route.Family == unix.AF_INET6

			addIndex := func(idx int) {
				if idx <= 0 {
					return
				}
				link, ok := lookupLink(idx)
				if !ok {
					return
				}
				attrs := link.Attrs()
				if attrs == nil {
					return
				}
				candidates = append(candidates, defaultRouteCandidate{
					index:    attrs.Index,
					name:     attrs.Name,
					linkType: link.Type(),
					up:       attrs.Flags&net.FlagUp != 0,
					virtual:  attrs.Flags&net.FlagLoopback != 0,
					metric:   metric,
					ipv6:     isIPv6,
				})
			}

			if len(route.MultiPath) == 0 {
				addIndex(route.LinkIndex)
			} else {
				for _, nh := range route.MultiPath {
					if nh == nil || nh.Flags&unix.RTNH_F_DEAD != 0 {
						continue
					}
					addIndex(nh.LinkIndex)
				}
			}
			return true
		},
	)
	if err != nil {
		return nil, E.Cause(err, "list routes")
	}
	return candidates, nil
}
