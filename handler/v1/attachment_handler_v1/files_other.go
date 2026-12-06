//go:build !unix

package attachment_handler_v1

import "os"

func openFileForDownload(root *os.Root, path string) (*os.File, error) {
	return root.Open(path)
}
