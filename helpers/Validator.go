package helpers

import (
	"ch/kirari04/videocms/models"
	"errors"
	"fmt"
	"net/http"

	"github.com/go-playground/validator/v10"
	"github.com/labstack/echo/v4"
)

var validate = validator.New()

func init() { models.RegisterValidation(validate) }

type ValidationError struct {
	FailedField string
	Tag         string
	Value       string
}

func ValidateStruct[T any](data T) []*ValidationError {
	var errors []*ValidationError
	err := validate.Struct(data)
	if err != nil {
		for _, err := range err.(validator.ValidationErrors) {
			var el ValidationError
			el.FailedField = err.Field()
			el.Tag = err.Tag()
			el.Value = err.Param()
			errors = append(errors, &el)
		}
	}
	return errors
}

func Validate[ValidationModel any](c echo.Context, validationModel *ValidationModel) (int, error) {
	err := c.Bind(validationModel)
	if err != nil {
		return http.StatusBadRequest, errors.New("malformated request")
	}

	if errors := ValidateStruct(validationModel); len(errors) > 0 {
		return http.StatusBadRequest, fmt.Errorf("%s [%s] : %s", errors[0].FailedField, errors[0].Tag, errors[0].Value)
	}

	return 0, nil
}

// ValidatePath binds route parameters only. A body or query string must
// never override an identifier already authorized by the media middleware.
func ValidatePath[T any](c echo.Context, request *T) (int, error) {
	if err := new(echo.DefaultBinder).BindPathParams(c, request); err != nil {
		return http.StatusBadRequest, errors.New("invalid request path")
	}
	if fields := ValidateStruct(request); len(fields) > 0 {
		return http.StatusBadRequest, fmt.Errorf("invalid %s", fields[0].FailedField)
	}
	return 0, nil
}
