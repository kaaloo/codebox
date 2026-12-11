package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
)

func portsCommand(args []string) (int, error) {
	if len(args) == 0 || args[0] == "list" {
		if len(args) > 1 {
			return 2, errors.New(ui18n.T("ports.usage"))
		}
		pc, err := codebox.DiscoverProject(".")
		if err != nil {
			return 1, err
		}
		pm, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(pc.Root))
		if err != nil {
			return 1, fmt.Errorf("%s %w", ui18n.T("ports.read_config_failed"), err)
		}
		if err := codebox.ValidatePortMappings(pm.Ports); err != nil {
			return 1, fmt.Errorf("%s %w", ui18n.T("ports.invalid_config"), err)
		}
		if len(pm.Ports) == 0 {
			fmt.Println(ui18n.T("ports.empty"))
			return 0, nil
		}
		for _, p := range pm.Ports {
			fmt.Printf("127.0.0.1:%d -> sandbox:%d (TCP)\n", p.Host, p.Guest)
		}
		return 0, nil
	}
	if len(args) != 2 || (args[0] != "add" && args[0] != "remove") {
		return 2, errors.New(ui18n.T("ports.usage"))
	}
	pc, err := codebox.DiscoverProject(".")
	if err != nil {
		return 1, err
	}
	path := codebox.ProjectManifestPath(pc.Root)
	pm, err := codebox.ReadProjectManifest(codebox.DefaultFS, path)
	if err != nil {
		return 1, fmt.Errorf("%s %w", ui18n.T("ports.read_config_failed"), err)
	}
	if err := codebox.ValidatePortMappings(pm.Ports); err != nil {
		return 1, fmt.Errorf("%s %w", ui18n.T("ports.invalid_config"), err)
	}
	ports := append([]codebox.PortMapping(nil), pm.Ports...)
	switch args[0] {
	case "add":
		parts := strings.Split(args[1], ":")
		if len(parts) > 2 {
			return 2, errors.New(ui18n.T("ports.invalid_mapping"))
		}
		host, err := parsePort(parts[0])
		if err != nil {
			return 2, err
		}
		guest := host
		if len(parts) == 2 {
			guest, err = parsePort(parts[1])
			if err != nil {
				return 2, err
			}
		}
		for _, p := range ports {
			if p.Host == host {
				return 2, errors.New(ui18n.Tf("ports.already_configured", map[string]any{"Port": host}))
			}
		}
		ports = append(ports, codebox.PortMapping{Host: host, Guest: guest})
	case "remove":
		host, err := parsePort(args[1])
		if err != nil {
			return 2, err
		}
		found := false
		filtered := ports[:0]
		for _, p := range ports {
			if p.Host == host {
				found = true
				continue
			}
			filtered = append(filtered, p)
		}
		if !found {
			return 1, errors.New(ui18n.Tf("ports.not_configured", map[string]any{"Port": host}))
		}
		ports = filtered
	}
	if err := codebox.ValidatePortMappings(ports); err != nil {
		return 2, err
	}
	if err := codebox.WriteProjectPorts(codebox.DefaultFS, path, ports); err != nil {
		return 1, err
	}
	fmt.Println(ui18n.Tp("ports.saved", len(ports), map[string]any{"Path": path}))
	fmt.Println(ui18n.T("ports.apply_on_create_only"))
	fmt.Println(ui18n.T("ports.apply_recreate_hint"))
	return 0, nil
}

func parsePort(value string) (uint16, error) {
	n, err := strconv.ParseUint(value, 10, 16)
	if err != nil || n == 0 {
		return 0, errors.New(ui18n.Tf("ports.invalid_tcp_port", map[string]any{"Port": value}))
	}
	return uint16(n), nil
}
