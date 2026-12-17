package agentcli

import (
	"fmt"
	"strings"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/ai-critic/server/projectinfo"
)

// remoteGitInfo asks the server for the facts about a checkout: its origin url
// and whether a ref exists. The client asks for facts, never for a git command.
func remoteGitInfo(cli *client.Client, dir string) (projectinfo.Response, error) {
	res, err := cli.ProjectGitInfo(projectinfo.Request{Dir: dir})
	if err != nil {
		return projectinfo.Response{}, err
	}
	return *res, nil
}

// remoteGitOriginURL answers the checkout's origin url.
func remoteGitOriginURL(cli *client.Client, dir string) (string, error) {
	res, err := remoteGitInfo(cli, dir)
	if err != nil {
		return "", fmt.Errorf("read remote git origin: %w", err)
	}
	if origin := strings.TrimSpace(res.Origin); origin != "" {
		return origin, nil
	}
	if res.OriginErr != "" {
		return "", fmt.Errorf("remote repository has no origin remote")
	}
	return "", fmt.Errorf("remote repository has no origin remote")
}

// remoteRefExists reports whether a ref exists in the remote checkout. A failed
// lookup answers false: the caller only branches on "is it there".
func remoteRefExists(cli *client.Client, dir, ref string) bool {
	res, err := cli.ProjectGitInfo(projectinfo.Request{Dir: dir, Ref: ref})
	if err != nil {
		return false
	}
	return res.RefExists
}
