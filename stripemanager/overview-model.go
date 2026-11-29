package stripemanager

type SubscriptionOverviewReply struct {
	ID                 string `json:"id" validate:"required"`
	CustomName         string `json:"customName,omitempty"`
	Acive              *bool  `json:"active" validate:"required"`
	SubscriptionStatus string `json:"subscriptionStatus" validate:"required"`
	CancelAtPeriodEnd  bool   `json:"cancelAtPeriodEnd"`
	ProductName        string `json:"productName" validate:"required"`
	ProductType        string `json:"productType" validate:"required"`
	StorageAmount      int    `json:"storageAmount" validate:"required"`
	UserCount          int64  `json:"userCount" validate:"required"`
	CanEditCustomName  bool   `json:"canEditCustomName"`
}

type OpenCloudSubscriptionChoice struct {
	ID         string `json:"id" validate:"required"`
	CustomName string `json:"customName,omitempty"`
}

type UpdateSubscriptionCustomNameRequest struct {
	SubscriptionID string `json:"subscriptionID" binding:"required" validate:"required"`
	CustomName     string `json:"customName" binding:"omitempty,max=80"`
}

type UpdateSubscriptionCustomNameReply struct {
	Success bool `json:"success" validate:"required"`
}
