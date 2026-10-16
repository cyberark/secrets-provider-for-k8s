package pushtofile

import (
	"bytes"
	"fmt"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/secrets/file_templates"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/utils"
	"io"
	"os"
	"path/filepath"

	"github.com/cyberark/conjur-authn-k8s-client/pkg/log"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/atomicwriter"
	"github.com/cyberark/secrets-provider-for-k8s/pkg/log/messages"
)

// pushToWriterFunc is the func definition for pushToWriter. It allows switching out pushToWriter
// for a mock implementation
type pushToWriterFunc func(
	writer io.Writer,
	groupName string,
	groupTemplate string,
	groupSecrets []*filetemplates.Secret,
) (bool, error)

// openWriteCloserFunc is the func definition for openFileAsWriteCloser. It allows switching
// out openFileAsWriteCloser for a mock implementation
type openWriteCloserFunc func(
	path string,
	permissions os.FileMode,
) (io.WriteCloser, error)

// checksumCache maps a secret group name to a sha256 checksum of the
// corresponding secret file content. This is used to detect changes in
// secret file content, so unchanged files aren't rewritten. Each file provider
// has its own cache.
type checksumCache map[string]utils.Checksum

// openFileAsWriteCloser opens a file to write-to with some permissions.
func openFileAsWriteCloser(path string, permissions os.FileMode) (io.WriteCloser, error) {
	dir := filepath.Dir(path)

	// Create the file here to capture any errors, instead of in atomicWriter.Close() which may be deferred and ignored
	err := os.MkdirAll(dir, os.ModePerm)
	if err != nil {
		return nil, fmt.Errorf("unable to mkdir when opening file to write at %q: %s", path, err)
	}

	wc, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, permissions)
	if err != nil {
		return nil, fmt.Errorf("unable to open file to write at %q: %s", path, err)
	}
	wc.Close()

	// Return an instance of an atomic writer
	atomicWriter := atomicwriter.NewAtomicWriter(path, permissions)

	return atomicWriter, nil
}

// pushToWriter takes a (group's) path, template and secrets, and processes the template
// to generate text content that is pushed to a writer, unless the content is unchanged
// since the last push for the group. push-to-file wraps around this.
func (c checksumCache) pushToWriter(
	writer io.Writer,
	groupName string,
	groupTemplate string,
	groupSecrets []*filetemplates.Secret,
) (bool, error) {
	fileContent, err := renderTemplate(groupName, groupTemplate, groupSecrets)
	if err != nil {
		return false, err
	}

	return c.writeContent(writer, fileContent, groupName)
}

// renderTemplate renders a group's template with the given secrets.
func renderTemplate(
	groupName string,
	groupTemplate string,
	groupSecrets []*filetemplates.Secret,
) (*bytes.Buffer, error) {
	secretsMap := map[string]*filetemplates.Secret{}
	for _, s := range groupSecrets {
		secretsMap[s.Alias] = s
	}

	tpl, err := filetemplates.GetTemplate(groupName, secretsMap).Parse(groupTemplate)
	if err != nil {
		return nil, err
	}

	// Render the secret file content
	tplData := filetemplates.TemplateData{
		SecretsArray: groupSecrets,
		SecretsMap:   secretsMap,
	}
	return filetemplates.RenderFile(tpl, tplData)
}

func (c checksumCache) writeContent(writer io.Writer, fileContent *bytes.Buffer, groupName string) (bool, error) {
	// Calculate a sha256 checksum on the content
	checksum, _ := utils.FileChecksum(fileContent)

	// If file contents haven't changed, don't rewrite the file
	if !utils.ContentHasChanged(groupName, checksum, c) {
		log.Info(messages.CSPFK018I)
		return false, nil
	}

	// Write the file and update the checksum
	if _, err := writer.Write(fileContent.Bytes()); err != nil {
		return false, err
	}
	c[groupName] = checksum

	return true, nil
}
