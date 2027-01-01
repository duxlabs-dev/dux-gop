//go:build !linux && !darwin

package gops

import "github.com/duxlabs-dev/dux-gop/models"

func (self *GopsUtil) fillLinkInfos(_ []*models.NetworkRateInfo) {}
