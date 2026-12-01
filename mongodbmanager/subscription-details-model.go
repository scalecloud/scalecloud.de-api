package mongodbmanager

type SubscriptionDetails struct {
	SubscriptionID string `bson:"subscriptionID" json:"subscriptionID" validate:"required"`
	CustomName     string `bson:"customName" json:"customName,omitempty"`
	AllocationPlan string `bson:"allocationPlan,omitempty" json:"allocationPlan,omitempty"`
}
