/*
Copyright The CloudNativePG Contributors
Copyright 2025, Opera Norway AS

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package instance

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	pgbackrestv1 "github.com/operasoftware/cnpg-plugin-pgbackrest/api/v1"
)

var _ = Describe("newSidecarClients", func() {
	It("does not let a hung read of the metrics block the reads of WAL archiving", func(ctx SpecContext) {
		key := client.ObjectKey{Namespace: testNamespace, Name: "archive"}
		entered := make(chan struct{})
		release := make(chan struct{})
		DeferCleanup(func() { close(release) })

		scheme := runtime.NewScheme()
		Expect(pgbackrestv1.AddToScheme(scheme)).To(Succeed())
		first := true
		base := fake.NewClientBuilder().WithScheme(scheme).
			WithObjects(&pgbackrestv1.Archive{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}).
			WithInterceptorFuncs(interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, k client.ObjectKey, obj client.Object,
					opts ...client.GetOption,
				) error {
					if first {
						first = false
						close(entered)
						<-release
					}
					return c.Get(ctx, k, obj, opts...)
				},
			}).Build()

		shared, metricsClient := newSidecarClients(base)

		go func() {
			defer GinkgoRecover()
			_ = metricsClient.Get(context.Background(), key, &pgbackrestv1.Archive{})
		}()
		Eventually(entered, "2s").Should(BeClosed())

		done := make(chan error, 1)
		go func() {
			defer GinkgoRecover()
			done <- shared.Get(ctx, key, &pgbackrestv1.Archive{})
		}()
		Eventually(done, "2s").Should(Receive(Succeed()))
	})
})
