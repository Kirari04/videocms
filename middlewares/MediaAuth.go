package middlewares

import (
	"ch/kirari04/videocms/auth"
	"ch/kirari04/videocms/models"
	"ch/kirari04/videocms/sharing"
	"net/http"

	"github.com/labstack/echo/v4"
)

const MediaClaimsContextKey = "media_claims"

func (f *Factory) MediaAuth() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			cookie, err := c.Cookie(auth.MediaCookieName)
			if err != nil || cookie.Value == "" {
				return c.String(http.StatusUnauthorized, "Missing media token")
			}

			token, claims, err := f.authService().VerifyMediaToken(cookie.Value)
			if err != nil || token == nil || claims == nil || !token.Valid {
				return c.String(http.StatusUnauthorized, "Invalid media token")
			}

			uuid := c.Param("UUID")
			if uuid == "" || claims.LinkUUID != uuid {
				return c.String(http.StatusForbidden, "Media token does not match requested video")
			}

			if claims.ShareToken != "" {
				share, err := sharing.Resolve(f.Deps.DB, claims.ShareToken)
				if err != nil || !share.AllowRead || share.AccessVersion != claims.ShareVersion {
					return c.String(http.StatusForbidden, "Shared access has expired or was revoked")
				}
				link, err := f.authService().ResolveSharedVideo(share, uuid)
				if err != nil {
					return c.NoContent(http.StatusForbidden)
				}
				if share.PasswordHash != "" || share.RequireCaptcha {
					cookie, err := c.Cookie(auth.FolderShareCookieName(share.Token))
					if err != nil || !f.authService().VerifyFolderShareToken(cookie.Value, share) {
						return c.String(http.StatusUnauthorized, "Unlock this share first")
					}
				}
				SetSharedVideo(c, link)
				claims.LinkUUID = link
			} else {
				var current models.Link
				if f.Deps.DB == nil || f.Deps.DB.Select("id").Where("uuid = ? AND file_id = ? AND user_id = ?", uuid, claims.FileID, claims.UserID).First(&current).Error != nil {
					return c.NoContent(http.StatusForbidden)
				}
			}
			c.Set(MediaClaimsContextKey, claims)
			return next(c)
		}
	}
}

func MediaClaims(c echo.Context) (*auth.MediaClaims, bool) {
	claims, ok := c.Get(MediaClaimsContextKey).(*auth.MediaClaims)
	return claims, ok
}

// Controllers query by the private UUID, but must emit only the scoped ID.
func SetSharedVideo(c echo.Context, link string) {
	c.Set("shared_video_id", c.Param("UUID"))
	for i, name := range c.ParamNames() {
		if name == "UUID" {
			c.ParamValues()[i] = link
			break
		}
	}
	c.Response().Header().Set("Cache-Control", "private, no-store")
}
func PublicVideoID(c echo.Context) string {
	if id, ok := c.Get("shared_video_id").(string); ok {
		return id
	}
	return c.Param("UUID")
}
