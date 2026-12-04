package main

import (
	"context"

	"github.com/egoist/mygo/plugins/imagepicker"
)

// pickImage opens the system photo picker (no permission needed, per MyGo's
// imagepicker plugin) and returns a copy in the app's temporary directory.
func pickImage() (string, error) {
	paths, err := imagepicker.Pick(context.Background(), imagepicker.Options{
		Kind:  imagepicker.Images,
		Limit: 1,
	})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil
	}
	return paths[0], nil
}
