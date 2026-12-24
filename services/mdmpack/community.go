package mdmpack

// communityService answers with ErrEnterpriseFeature.
type communityService struct{}

func (communityService) Build(Input) (*Pack, error) { return nil, ErrEnterpriseFeature }
