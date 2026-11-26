package handler

import "branchask/internal/model"

func (s *Server) resolveSurveyAccess(user model.User, sv model.Survey) (model.SurveyAccess, error) {
	if sv.OwnerID.Valid && sv.OwnerID.Int64 == user.ID {
		return model.AccessOwner, nil
	}
	if user.IsAdmin() {
		return model.AccessAdmin, nil
	}
	perm, err := s.DB.GetSurveySharePermission(sv.ID, user.ID)
	if err != nil {
		return model.AccessNone, err
	}
	switch perm {
	case model.PermCoEditor:
		return model.AccessCoEditor, nil
	case model.PermResponsesOnly:
		return model.AccessResponsesOnly, nil
	default:
		return model.AccessNone, nil
	}
}
