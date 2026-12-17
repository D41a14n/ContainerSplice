FROM ACCOUNT.dkr.ecr.us-east-1.amazonaws.com/cf-bench-v3/java@sha256:aefbdc418c9bc16e06e91394d74dfd3bb2084a59b9e6c0f4e2a87beff5d5cc0e
LABEL org.opencontainers.image.title="financialweb04" com.example.team="payments"
ENV SPRING_PROFILES_ACTIVE=prod JAVA_TOOL_OPTIONS="-XX:MaxRAMPercentage=75"
WORKDIR /financialweb04
COPY --chown=10001:10001 build/financialweb04/ /financialweb04/
USER 10001
EXPOSE 8080
ENTRYPOINT ["java", "-jar", "/financialweb04/apps/web/financialweb04.jar"]
