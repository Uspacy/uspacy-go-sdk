package api

import (
	"context"
	"fmt"
	"net/url"

	"github.com/Uspacy/uspacy-go-sdk/v2/task"
)

// CreateTask creates a task from form values and returns it.
func (us *Uspacy) CreateTask(ctx context.Context, taskData url.Values, opts ...RequestOption) (task.Task, error) {
	resp, err := us.doPostEncodedForm(ctx, us.buildURL(task.VersionUrl, task.TaskUrl), taskData, opts...)
	return decodeJSON[task.Task](resp, err)
}

// CreateTaskThroughMap creates a task from a JSON body and returns it with the HTTP status
// code.
func (us *Uspacy) CreateTaskThroughMap(ctx context.Context, taskData map[string]any, opts ...RequestOption) (task.Task, int, error) {
	resp, code, err := us.doPost(ctx, us.buildURL(task.VersionUrl, task.TaskUrl), taskData, opts...)
	v, err := decodeJSON[task.Task](resp, err)
	return v, code, err
}

// CreateTransferTask creates tasks in bulk through the transfer endpoint and returns the
// result with the HTTP status code.
func (us *Uspacy) CreateTransferTask(ctx context.Context, body any, opts ...RequestOption) (task.TransferTaskOutput, int, error) {
	resp, code, err := us.doPost(ctx, us.buildURL(task.VersionUrl, task.TransferUrl), body, opts...)
	v, err := decodeJSON[task.TransferTaskOutput](resp, err)
	return v, code, err
}

// PatchTask updates a task and returns it.
func (us *Uspacy) PatchTask(ctx context.Context, taskId int, taskData map[string]any, opts ...RequestOption) (task.Task, error) {
	resp, err := us.doPatch(ctx, us.buildURL(task.VersionUrl, fmt.Sprintf(task.TaskIdUrl, taskId)), taskData, opts...)
	return decodeJSON[task.Task](resp, err)
}

// GetTaskFields returns the task fields.
func (us *Uspacy) GetTaskFields(ctx context.Context, opts ...RequestOption) ([]task.Field, error) {
	body, err := us.doGet(ctx, us.buildURL(task.VersionUrl, task.TaskUrl, task.FieldUrl), opts...)
	resp, err := decodeJSON[task.TaskFields](body, err)
	if err != nil {
		return nil, err
	}
	return resp.Fields, nil
}

// GetTasksList returns the tasks matching params.
func (us *Uspacy) GetTasksList(ctx context.Context, params url.Values, opts ...RequestOption) (task.TasksList, error) {
	body, err := us.doGet(ctx, withQuery(us.buildURL(task.VersionUrl, task.TaskUrl), params), opts...)
	return decodeJSON[task.TasksList](body, err)
}

// GetTasksWithFilters returns the tasks matching params, each as a map of its raw JSON fields.
func (us *Uspacy) GetTasksWithFilters(ctx context.Context, params url.Values, opts ...RequestOption) ([]map[string]any, error) {
	body, err := us.doGet(ctx, withQuery(us.buildURL(task.VersionUrl, task.TaskUrl), params), opts...)
	resp, err := decodeJSON[struct {
		Data []map[string]any `json:"data"`
	}](body, err)
	if err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// GetTaskById returns a task by ID as a map of its raw JSON fields. params is optional;
// pass nil for none.
func (us *Uspacy) GetTaskById(ctx context.Context, taskId int, params url.Values, opts ...RequestOption) (map[string]any, error) {
	urlStr := withQuery(us.buildURL(task.VersionUrl, fmt.Sprintf(task.TaskIdUrl, taskId)), params)
	body, err := us.doGet(ctx, urlStr, opts...)
	return decodeJSON[map[string]any](body, err)
}

// GetTaskStagesByGroupId returns the kanban stages of a group's tasks.
func (us *Uspacy) GetTaskStagesByGroupId(ctx context.Context, groupId int, opts ...RequestOption) ([]task.TaskGroupStage, error) {
	params := url.Values{}
	params.Set("groupId", fmt.Sprintf("%d", groupId))
	body, err := us.doGet(ctx, withQuery(us.buildURL(task.VersionUrl, task.KanbanStages), params), opts...)
	resp, err := decodeJSON[task.TaskGroupStages](body, err)
	if err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// GetTemplateById returns a task template by ID.
func (us *Uspacy) GetTemplateById(ctx context.Context, templateId int, opts ...RequestOption) (task.Template, error) {
	body, err := us.doGet(ctx, us.buildURL(task.VersionUrl, task.TemplateUrl, fmt.Sprintf("%d", templateId)), opts...)
	return decodeJSON[task.Template](body, err)
}

// CreateTaskStage creates a task kanban stage and returns it with the HTTP status code.
func (us *Uspacy) CreateTaskStage(ctx context.Context, stageData task.TaskGroupStage, opts ...RequestOption) (task.TaskGroupStage, int, error) {
	body, code, err := us.doPost(ctx, us.buildURL(task.VersionUrl, task.KanbanStages), stageData, opts...)
	v, err := decodeJSON[task.TaskGroupStage](body, err)
	return v, code, err
}

// DeleteTaskStage deletes a task kanban stage.
func (us *Uspacy) DeleteTaskStage(ctx context.Context, stageId int, opts ...RequestOption) (err error) {
	_, err = us.doDelete(ctx, us.buildURL(task.VersionUrl, task.KanbanStages, fmt.Sprintf("%d", stageId)), nil, opts...)
	return err
}

// TaskStatusReady marks a task as ready.
func (us *Uspacy) TaskStatusReady(ctx context.Context, taskId int, opts ...RequestOption) (err error) {
	_, err = us.doPatch(ctx, us.buildURL(task.VersionUrl, fmt.Sprintf(task.TaskIdUrl, taskId), task.TaskStatusReady), nil, opts...)
	return err
}

// CreateTaskField creates a task field and returns it with the HTTP status code.
func (us *Uspacy) CreateTaskField(ctx context.Context, fieldData task.Field, opts ...RequestOption) (task.Field, int, error) {
	body, code, err := us.doPost(ctx, us.buildURL(task.VersionUrl, task.TaskUrl, task.FieldUrl), fieldData, opts...)
	v, err := decodeJSON[task.Field](body, err)
	return v, code, err
}

// GetTaskListValues returns the values of the list field of tasks with the given code.
func (us *Uspacy) GetTaskListValues(ctx context.Context, code string, opts ...RequestOption) ([]task.ListValue, error) {
	body, err := us.doGet(ctx, us.buildURL(task.VersionUrl, task.TaskUrl, fmt.Sprintf(task.ListsUrl, code)), opts...)
	return decodeJSON[[]task.ListValue](body, err)
}

// CreateTaskListValues adds values to the list field of tasks with the given code and
// returns all of the field's values. The backend makes the Value of a new value from the
// given one (a title "Червоний" becomes "cervonii"); a value that already exists (same
// Value) is updated.
func (us *Uspacy) CreateTaskListValues(ctx context.Context, code string, values []task.ListValue, opts ...RequestOption) ([]task.ListValue, error) {
	body, _, err := us.doPost(ctx, us.buildURL(task.VersionUrl, task.TaskUrl, fmt.Sprintf(task.ListsUrl, code)), values, opts...)
	return decodeJSON[[]task.ListValue](body, err)
}
