// Run once against an explicitly selected database. Dry run by default.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
	"github.com/openimsdk/tools/db/mongoutil"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

var mongoURIPattern = regexp.MustCompile(`mongodb(?:\+srv)?://[^\s"'<>]+`)

func main() {
	apply := flag.Bool("apply", false, "remove obsolete user ID search tokens")
	database := flag.String("database", "", "target database")
	flag.Parse()
	uri := os.Getenv("OPENMEETING_MONGO_URI")
	if uri == "" || *database == "" {
		fmt.Fprintln(os.Stderr, "set OPENMEETING_MONGO_URI and -database")
		os.Exit(2)
	}
	if err := run(uri, *database, *apply, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "search cleanup failed: %s\n", safeErrorReason(err, uri))
		os.Exit(1)
	}
}

func safeErrorReason(err error, uri string) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if uri != "" {
		msg = strings.ReplaceAll(msg, uri, "<redacted-uri>")
		if parsed, parseErr := url.Parse(uri); parseErr == nil {
			if parsed.User != nil {
				if rawUser := parsed.User.String(); rawUser != "" {
					msg = strings.ReplaceAll(msg, rawUser, "<redacted-credentials>")
				}
				if pwd, ok := parsed.User.Password(); ok && pwd != "" {
					msg = strings.ReplaceAll(msg, pwd, "<redacted>")
				}
			}
			if parsed.Host != "" {
				msg = strings.ReplaceAll(msg, parsed.Host, "<redacted-host>")
			}
		}
	}
	return mongoURIPattern.ReplaceAllString(msg, "<redacted-uri>")
}

func run(uri, db string, apply bool, out io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		return err
	}
	defer client.Disconnect(ctx)
	coll := client.Database(db).Collection("user")
	filter := bson.M{
		"user_id":         bson.M{"$type": "string", "$gt": ""},
		"search_tokens.0": bson.M{"$exists": true},
		"$expr": bson.M{
			"$in": bson.A{
				bson.M{"$toLower": "$user_id"},
				bson.M{"$cond": bson.A{bson.M{"$isArray": "$search_tokens"}, "$search_tokens", bson.A{}}},
			},
		},
	}
	users, err := mongoutil.Find[*model.User](ctx, coll, filter)
	if err != nil {
		return err
	}
	return cleanupUsers(ctx, users, apply, out, func(ctx context.Context, user *model.User, remove []string) error {
		result, err := coll.UpdateOne(
			ctx,
			bson.M{"user_id": user.UserID, "search_tokens": user.SearchTokens},
			bson.M{"$pullAll": bson.M{"search_tokens": remove}},
		)
		if err != nil {
			return err
		}
		if result.MatchedCount != 1 {
			return fmt.Errorf("concurrent change")
		}
		return nil
	})
}

func cleanupUsers(
	ctx context.Context,
	users []*model.User,
	apply bool,
	out io.Writer,
	removeFn func(context.Context, *model.User, []string) error,
) error {
	count := 0
	for _, user := range users {
		remove := model.LegacyUserIDTokensToStrip(user)
		if len(remove) == 0 {
			continue
		}
		count++
		if !apply {
			continue
		}
		if err := removeFn(ctx, user, remove); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(out, "apply=%t candidates=%d\n", apply, count)
	return err
}
