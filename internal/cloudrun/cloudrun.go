// Package cloudrun はCloud Runのジョブを起動する。
package cloudrun

import (
	"context"
	"fmt"
	"regexp"

	"google.golang.org/api/option"
	"google.golang.org/api/run/v2"
)

var jobPattern = regexp.MustCompile(`^projects/[a-z0-9:.-]+/locations/[a-z0-9-]+/jobs/[a-z0-9-]+$`)

// Job はCloud Runのジョブ。
type Job struct {
	name string
	jobs *run.ProjectsLocationsJobsService
}

// OpenJob は「projects/<プロジェクト>/locations/<リージョン>/jobs/<名前>」の形で指定したジョブを使う。
// 認証には、Google Cloudのアプリケーションのデフォルト認証情報を使う。
func OpenJob(ctx context.Context, name string, options ...option.ClientOption) (*Job, error) {
	if !jobPattern.MatchString(name) {
		return nil, fmt.Errorf("invalid job %q: want projects/PROJECT/locations/REGION/jobs/NAME", name)
	}
	service, err := run.NewService(ctx, options...)
	if err != nil {
		return nil, fmt.Errorf("open cloud run: %w", err)
	}
	return &Job{name: name, jobs: service.Projects.Locations.Jobs}, nil
}

// Launch はジョブの起動を指示する。動き出すのは待たない。
//
// 引数や環境変数は変えない。変えるには、より強い権限が要る。
func (j *Job) Launch(ctx context.Context) error {
	operation, err := j.jobs.Run(j.name, &run.GoogleCloudRunV2RunJobRequest{}).Context(ctx).Do()
	if err != nil {
		return err
	}
	if operation.Error != nil {
		return fmt.Errorf("run job: %s", operation.Error.Message)
	}
	return nil
}
