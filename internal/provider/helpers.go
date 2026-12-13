package provider

import (
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// stringOrNull maps a nullable API string onto a framework string value.
func stringOrNull(value *string) types.String {
	if value == nil {
		return types.StringNull()
	}
	return types.StringValue(*value)
}
