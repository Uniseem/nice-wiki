package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/keygen"
	"nice-wiki/libs/platform/privatehttp"
)

func (s settings) configure(modules []string) (map[string]platform.ServiceConfig, error) {
	configDir := filepath.Join(s.directory, "config")
	secrets := filepath.Join(s.directory, "secrets")
	budget := filepath.Join(secrets, "budget")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		return nil, err
	}
	anchors := filepath.Join(configDir, "trust-anchors.json")
	keys := make([]keygen.Service, 0, len(modules))
	dataDirectories := make(map[string]string, len(modules))
	dependencies := make(map[string]string, len(modules))
	for _, module := range modules {
		keys = append(keys, keygen.Service{Slug: module, SecretsDir: filepath.Join(secrets, module)})
		dataDirectories[module] = filepath.Join(s.directory, "data", module)
		dependencies[module] = "http://" + privatehttp.Address(module)
	}
	delete(dependencies, "portal")
	if err := keygen.Ensure(keys, anchors, false, 1, budget); err != nil {
		return nil, err
	}
	budgetRef, err := writeKeyReference(budget, "budget")
	if err != nil {
		return nil, err
	}
	web, node, worker, err := prepareAssets(s.directory)
	if err != nil {
		return nil, err
	}
	var deployment mcpDeploymentManifest
	if s.mcpManifest != "" {
		deployment, err = readMCPDeployment(s.mcpManifest, s.directory)
		if err != nil {
			return nil, err
		}
	}
	configs := make(map[string]platform.ServiceConfig, len(modules))
	for _, entry := range keys {
		module := entry.Slug
		signing, err := writeKeyReference(entry.SecretsDir, "signing")
		if err != nil {
			return nil, err
		}
		config := platform.ServiceConfig{
			Module: module, DataRoot: dataDirectories[module], Listen: privatehttp.Address(module),
			TrustAnchorRef: anchors, SigningKeyRef: signing, Dependencies: dependencies,
			PublicBaseURL: s.publicURL, AllowLocalHTTP: s.localHTTP, ReportingTimeZone: "Asia/Shanghai",
		}
		if module == "portal" {
			config.TrustedProxyCIDRs = s.trustedProxyCIDRs
			config.MCPDeploymentRoot, config.MCPDeploymentFiles = deployment.Root, deployment.Files
			config.Listen, config.WebAssets = s.listen, web
			config.DelegationKeyRef, err = writeKeyReference(entry.SecretsDir, "delegation")
			if err != nil {
				return nil, err
			}
		}
		if module == "agent" {
			config.AgentExecutable, config.AgentWorker = node, worker
		}
		if module == "portal" || module == "traffic-guard" {
			config.BudgetKeyRef = budgetRef
		}
		if module == "model-gateway" || module == "data-protection" {
			config.MasterKeyRef = filepath.Join(entry.SecretsDir, "master-key")
			if err = ensureMasterKey(config.MasterKeyRef); err != nil {
				return nil, err
			}
		}
		if module == "data-protection" {
			config.BackupSecretsDir = secrets
			config.BackupSources = make(map[string]string, len(modules)-1)
			for name, dir := range dataDirectories {
				if name != module {
					config.BackupSources[name] = dir
				}
			}
		}
		configs[module] = config
	}
	return configs, nil
}

func writeKeyReference(dir, purpose string) (string, error) {
	id, path, err := keygen.LatestKey(dir, purpose)
	if err != nil {
		return "", err
	}
	ref := filepath.Join(dir, purpose+"-key.json")
	err = writeFile(ref, 0600, func(file *os.File) error {
		return json.NewEncoder(file).Encode(platform.SigningKey{KeyID: id, PrivateKeyRef: path})
	})
	return ref, err
}

func ensureMasterKey(path string) error {
	if _, err := os.Stat(path); err == nil || !os.IsNotExist(err) {
		return err
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return writeFile(path, 0600, func(file *os.File) error {
		_, err := file.Write(key)
		return err
	})
}

func writeFile(path string, mode fs.FileMode, write func(*os.File) error) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".write-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := file.Chmod(mode); err != nil {
		return err
	}
	if err := write(file); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func lockDirectory(dir string) (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(dir, ".site-lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("获取站点数据目录锁：%w", err)
	}
	return lock, nil
}
