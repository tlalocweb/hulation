package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/tlalocweb/hulation/utils"
	"gopkg.in/yaml.v3"
)

func saveServerCredentials(filename, name string, entry ServerEntry) error {
	if info, err := os.Lstat(filename); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("the Hula client configuration must be a regular file")
	}
	content, err := os.ReadFile(filename)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	dir := filepath.Dir(filename)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".hulactl-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(content)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}

	values := []struct{ field, value string }{
		{"url", entry.URL},
		{"token", entry.Token},
	}
	if entry.PostQuantumCA != "" {
		values = append(values, struct{ field, value string }{"post_quantum_ca", entry.PostQuantumCA})
	}
	for _, pair := range values {
		var value yaml.Node
		value.SetString(pair.value)
		if err := utils.ModifyYamlFile(file.Name(), []string{"servers", name, pair.field}, &value); err != nil {
			return err
		}
	}
	return os.Rename(file.Name(), filename)
}
